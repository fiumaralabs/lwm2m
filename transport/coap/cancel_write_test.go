package coap

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/server"
	piondtls "github.com/pion/dtls/v4"
	"github.com/pion/dtls/v4/pkg/crypto/ciphersuite"
	"github.com/plgd-dev/go-coap/v3/message"
	"github.com/plgd-dev/go-coap/v3/message/codes"
	"github.com/plgd-dev/go-coap/v3/net/blockwise"
	"github.com/plgd-dev/go-coap/v3/udp/coder"
)

// The end of a request must not interrupt a write: go-coap closes a DTLS
// session whose write is interrupted (#982).

// dtls13PSK makes a PSK client use DTLS 1.3.
var dtls13PSK = with(dtls13, piondtls.WithCipherSuites(ciphersuite.TLS_AES_128_GCM_SHA256))

// burst sends pairs of large notifications back to back, each pair once the
// device has answered the request for the last block of the one before. It
// returns the last value, or the error that ended the session.
func (p *rawPeer) burst(tok message.Token, pairs int) (body string, err error) {
	value := func(seq int) string { return strings.Repeat(fmt.Sprintf("%07d ", seq), 188) } // three blocks
	buf := make([]byte, 2048)
	// answer serves the current value until the last block is sent, or, if
	// all, until no request comes for a while.
	answer := func(wait time.Duration, all bool) error {
		for {
			_ = p.conn.SetReadDeadline(time.Now().Add(wait))
			n, err := p.conn.Read(buf)
			var netErr net.Error
			if errors.As(err, &netErr) && netErr.Timeout() {
				return nil
			}
			if err != nil {
				return err
			}
			m := message.Message{Options: make(message.Options, 0, 32)}
			if _, err := coder.DefaultCoder.Decode(buf[:n], &m); err != nil {
				return err
			}
			v, err := m.Options.GetUint32(message.Block2)
			if err != nil || m.Code != codes.GET {
				continue // an ACK
			}
			szx, num, _, _ := blockwise.DecodeBlockOption(v)
			if err := p.write(blockResponse(m, body, false, szx, num)); err != nil {
				return err
			}
			if num == 2 && !all {
				return nil
			}
		}
	}
	for i := range pairs {
		for seq := 2*i + 2; seq < 2*i+4; seq++ {
			body = value(seq)
			if err := p.write(p.notification(tok, uint32(seq), body, false)); err != nil {
				return body, fmt.Errorf("pair %d: %w", i, err)
			}
		}
		if err := answer(time.Second, false); err != nil {
			return body, fmt.Errorf("pair %d: %w", i, err)
		}
	}
	return body, answer(500*time.Millisecond, true)
}

// bursts runs burst on n DTLS sessions at once. It returns how many ended,
// and checks that the others delivered their last value last.
func bursts(t *testing.T, h *harness, n, pairs int, opts ...piondtls.ClientOption) (closed int) {
	t.Helper()
	var wg sync.WaitGroup
	peers, obs, last, errs := make([]*rawPeer, n), make([]*server.Observation, n), make([]string, n), make([]error, n)
	toks := make([]message.Token, n)
	for i := range peers {
		peers[i] = h.rawPeer(t, fmt.Sprintf("raw%d", i), true, opts...)
		peers[i].register(peers[i].ep)
		obs[i], toks[i] = peers[i].observe(h, "/3/0/0", 1)
	}
	for i, d := range peers {
		wg.Go(func() { last[i], errs[i] = d.burst(toks[i], pairs) })
	}
	wg.Wait()
	newest := map[string]string{}
	h.ev.mu.Lock()
	for _, e := range h.ev.l {
		if n, ok := e.(server.Notification); ok {
			newest[n.Observation.ID] = string(n.Response.Payload)
		}
	}
	h.ev.mu.Unlock()
	for i := range peers {
		if errs[i] != nil {
			closed++
			t.Logf("session %d ended: %v", i, errs[i])
		} else if got := newest[obs[i].ID]; got != last[i] {
			t.Errorf("session %d: last value delivered %.8q, want %.8q", i, got, last[i])
		}
	}
	return closed
}

// A newer notification that arrives while the server writes a request for the
// older one ends that transfer, not the DTLS session.
func TestSupersededTransferKeepsDTLSSession(t *testing.T) {
	for name, opts := range map[string][]piondtls.ClientOption{"1.2": nil, "1.3": dtls13PSK} {
		t.Run(name, func(t *testing.T) {
			const n = 20
			if closed := bursts(t, newHarness(t), n, 100, opts...); closed > 0 {
				t.Errorf("%d of %d sessions closed", closed, n)
			}
		})
	}
}

// A caller that gives up on a request, at any moment, does not end the
// client's connection.
func TestCancelledRequestKeepsConnection(t *testing.T) {
	cancelReads := func(t *testing.T, h *harness, ep string) {
		t.Helper()
		reg, ok := h.srv.Store().ByEndpoint(ep)
		if !ok {
			t.Fatal("not registered")
		}
		for i := range 2000 {
			ctx, cancel := context.WithCancel(h.ctx)
			time.AfterFunc(time.Duration(rand.IntN(100))*time.Microsecond, cancel)
			_, _ = h.srv.Read(ctx, ep, p("/3/0/0"), server.ReadOptions{})
			cancel()
			if reg.Peer().(*coapPeer).Context().Err() != nil {
				t.Fatalf("connection closed after %d cancelled requests", i+1)
			}
		}
		if _, err := h.srv.Read(h.ctx, ep, p("/3/0/0"), server.ReadOptions{}); err != nil {
			t.Errorf("Read after the cancelled ones: %v", err)
		}
	}
	for name, opts := range map[string][]piondtls.ClientOption{"dtls 1.2": nil, "dtls 1.3": dtls13PSK} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			d := h.rawPeer(t, "raw", true, opts...)
			d.register("raw")
			_ = d.conn.SetReadDeadline(time.Time{}) // register set one of 3 s, less than a loaded machine needs
			go func() {
				buf := make([]byte, 2048)
				for {
					n, err := d.conn.Read(buf)
					if err != nil {
						return
					}
					m := message.Message{Options: make(message.Options, 0, 32)}
					if _, err := coder.DefaultCoder.Decode(buf[:n], &m); err == nil && m.Code == codes.GET {
						_ = d.write(message.Message{Type: message.Acknowledgement, Code: codes.Content, MessageID: m.MessageID, Token: m.Token, Payload: []byte("x")})
					}
				}
			}()
			cancelReads(t, h, "raw")
		})
	}
	eachTCP(t, func(t *testing.T, h *tcpHarness, overTLS bool) {
		h.registered("stream", overTLS)
		cancelReads(t, h.harness, "stream")
	})
}
