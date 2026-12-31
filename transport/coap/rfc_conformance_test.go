package coap

import (
	"context"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/testclient"
	piondtls "github.com/pion/dtls/v4"
	"github.com/plgd-dev/go-coap/v3/message"
	"github.com/plgd-dev/go-coap/v3/message/codes"
	"github.com/plgd-dev/go-coap/v3/net/blockwise"
	"github.com/plgd-dev/go-coap/v3/udp/coder"
)

// These tests check the CoAP message layer under the LwM2M core against
// RFC 7252 and RFC 7959 (#982). The device is a plain socket, so nothing on
// its side retransmits, acknowledges or reassembles by itself.

// rawPeer is a device that sends and receives single CoAP datagrams.
type rawPeer struct {
	t    *testing.T
	conn net.Conn
	mid  int32
}

// overUDPAndDTLS runs f with a registered raw peer "raw" on each transport.
func overUDPAndDTLS(t *testing.T, timeout time.Duration, f func(*testing.T, *harness, *rawPeer)) {
	for _, secure := range []bool{false, true} {
		name := "udp"
		if secure {
			name = "dtls"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, func(c *server.Config) { c.RequestTimeout = timeout })
			p := h.rawPeer(t, "raw", secure)
			p.register("raw")
			f(t, h, p)
		})
	}
}

func (h *harness) rawPeer(t *testing.T, ep string, secure bool) *rawPeer {
	t.Helper()
	var conn net.Conn
	var err error
	if secure {
		key := []byte("0123456789abcdef")
		if err := h.srv.Security().Put(server.SecurityInfo{Endpoint: ep, PSKIdentity: ep, PSKKey: key}); err != nil {
			t.Fatal(err)
		}
		addr, _ := net.ResolveUDPAddr("udp", h.dtls)
		conn, err = piondtls.Dial("udp", addr, testclient.PSKConfig(ep, key)...)
	} else {
		conn, err = net.Dial("udp", h.addr)
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return &rawPeer{t: t, conn: conn, mid: 1000}
}

func (p *rawPeer) send(m message.Message) {
	p.t.Helper()
	size, err := coder.DefaultCoder.Size(m)
	if err != nil {
		p.t.Fatal(err)
	}
	buf := make([]byte, size)
	if _, err := coder.DefaultCoder.Encode(m, buf); err != nil {
		p.t.Fatal(err)
	}
	if _, err := p.conn.Write(buf); err != nil {
		p.t.Fatal(err)
	}
}

// recv returns the next datagram, or false after d.
func (p *rawPeer) recv(d time.Duration) (message.Message, bool) {
	p.t.Helper()
	buf := make([]byte, 2048)
	_ = p.conn.SetReadDeadline(time.Now().Add(d))
	n, err := p.conn.Read(buf)
	if err != nil {
		return message.Message{}, false
	}
	m := message.Message{Options: make(message.Options, 0, 32)}
	if _, err := coder.DefaultCoder.Decode(buf[:n], &m); err != nil {
		p.t.Fatal(err)
	}
	return m, true
}

func (p *rawPeer) mustRecv(what string) message.Message {
	p.t.Helper()
	m, ok := p.recv(3 * time.Second)
	if !ok {
		p.t.Fatalf("no %s", what)
	}
	return m
}

// request is a new CON request with its own message ID.
func (p *rawPeer) request(code codes.Code, path string, payload []byte, opts ...message.Option) message.Message {
	p.mid++
	m := message.Message{Type: message.Confirmable, Code: code, MessageID: p.mid, Token: message.Token{byte(p.mid >> 8), byte(p.mid)}, Payload: payload}
	for _, s := range strings.Split(path, "/") {
		m.Options = m.Options.Add(message.Option{ID: message.URIPath, Value: []byte(s)})
	}
	for _, o := range opts {
		m.Options = m.Options.Add(o)
	}
	return m
}

func registerQuery(ep string) []message.Option {
	var opts []message.Option
	for _, q := range []string{"ep=" + ep, "lt=300", "lwm2m=1.1"} {
		opts = append(opts, message.Option{ID: message.URIQuery, Value: []byte(q)})
	}
	return opts
}

func (p *rawPeer) register(ep string) {
	p.t.Helper()
	p.send(p.request(codes.POST, "rd", []byte("</3/0>"), registerQuery(ep)...))
	if r := p.mustRecv("Register response"); r.Code != codes.Created {
		p.t.Fatalf("register: %v", r)
	}
}

func uintOption(id message.OptionID, v uint32) message.Option {
	return message.Option{ID: id, Value: uintValue(v)}
}

func blockOption(id message.OptionID, szx blockwise.SZX, num int64, more bool) message.Option {
	v, _ := blockwise.EncodeBlockOption(szx, num, more)
	return uintOption(id, v)
}

// readAsync starts a Read of /3/0/0 and returns its result.
func (h *harness) readAsync(ep string) <-chan error {
	done := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		_, err := h.srv.Read(ctx, ep, p("/3/0/0"), server.ReadOptions{})
		done <- err
	}()
	return done
}

// A Reset in reply to a request ends the exchange at once (RFC 7252 §4.2).
//
// Proves: COAP-02
func TestResetFailsRequest(t *testing.T) {
	overUDPAndDTLS(t, 5*time.Second, func(t *testing.T, h *harness, d *rawPeer) {
		done := h.readAsync("raw")
		req := d.mustRecv("Read request")
		d.send(message.Message{Type: message.Reset, Code: codes.Empty, MessageID: req.MessageID})
		select {
		case err := <-done:
			if err == nil {
				t.Fatal("Read succeeded after a Reset")
			}
		case <-time.After(time.Second):
			t.Fatal("Read still waiting 1 s after the Reset")
		}
	})
}

// A CoAP ping (an Empty CON) is answered with a Reset (RFC 7252 §4.3).
//
// Proves: COAP-03
func TestPingGetsReset(t *testing.T) {
	overUDPAndDTLS(t, 5*time.Second, func(t *testing.T, h *harness, d *rawPeer) {
		d.send(message.Message{Type: message.Confirmable, Code: codes.Empty, MessageID: 4242})
		if m := d.mustRecv("ping reply"); m.Type != message.Reset || m.Code != codes.Empty || m.MessageID != 4242 {
			t.Fatalf("ping reply %v, want an Empty RST with message ID 4242", m)
		}
	})
}

// A retransmitted Block1 block gets the original response, also when it is
// the last one, and the request takes effect once (RFC 7252 §4.5).
//
// Proves: COAP-04
func TestRetransmittedFinalBlock1(t *testing.T) {
	overUDPAndDTLS(t, 5*time.Second, func(t *testing.T, h *harness, d *rawPeer) {
		body := []byte("</3/0>,</4/0>,</5/0>")
		for num := int64(0); num < 2; num++ {
			more := num == 0
			end := min((num+1)*16, int64(len(body)))
			req := d.request(codes.POST, "rd", body[num*16:end], append(registerQuery("raw"), blockOption(message.Block1, blockwise.SZX16, num, more))...)
			want := codes.Created
			if more {
				want = codes.Continue
			}
			d.send(req)
			orig := d.mustRecv("block response")
			d.send(req)
			dup := d.mustRecv("response to the repeated block")
			if orig.Code != want || dup.Code != want || dup.MessageID != orig.MessageID {
				t.Fatalf("block %d: %v, repeated %v; want %v twice", num, orig, dup, want)
			}
			a, _ := orig.Options.LocationPath()
			if b, _ := dup.Options.LocationPath(); a != b {
				t.Fatalf("repeated block registered again: %s, then %s", a, b)
			}
		}
	})
}

// A malformed datagram is dropped; the peer stays usable (RFC 7252 §4.2, §4.3).
//
// Proves: COAP-06
func TestMalformedDatagramKeepsPeer(t *testing.T) {
	overUDPAndDTLS(t, 5*time.Second, func(t *testing.T, h *harness, d *rawPeer) {
		for _, b := range [][]byte{{0x5f, 0x01, 0x00, 0x01}, {0x40}} { // NON with reserved token length 15; truncated header
			if _, err := d.conn.Write(b); err != nil {
				t.Fatal(err)
			}
		}
		time.Sleep(100 * time.Millisecond)
		done := h.readAsync("raw")
		req := d.mustRecv("Read request after a malformed datagram")
		d.send(message.Message{Type: message.Acknowledgement, Code: codes.Content, MessageID: req.MessageID, Token: req.Token, Payload: []byte("x")})
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	})
}

// A peer whose handler is stuck and whose queue is full does not stop the
// listener from serving other peers.
func TestFullPeerQueueDoesNotBlockOthers(t *testing.T) {
	t.Parallel()
	release, stuck := make(chan struct{}), make(chan struct{}, 1)
	h := newHarness(t, func(c *server.Config) {
		c.OnNotificationPersist = func(server.Notification) error {
			stuck <- struct{}{}
			<-release
			return nil
		}
	})
	defer close(release)
	d := h.rawPeer(t, "raw", false)
	d.register("raw")
	observed := make(chan error, 1)
	go func() {
		_, _, err := h.srv.Observe(h.ctx, "raw", p("/3/0/0"), server.ObserveOptions{})
		observed <- err
	}()
	req := d.mustRecv("Observe request")
	d.send(message.Message{Type: message.Acknowledgement, Code: codes.Content, MessageID: req.MessageID, Token: req.Token,
		Options: message.Options{uintOption(message.Observe, 1), uintOption(message.ContentFormat, 0)}, Payload: []byte("a")})
	// Wait: go-coap starts a second reader for a peer with a request in flight.
	if err := <-observed; err != nil {
		t.Fatal(err)
	}
	d.send(message.Message{Type: message.Confirmable, Code: codes.Content, MessageID: 9000, Token: req.Token,
		Options: message.Options{uintOption(message.Observe, 2), uintOption(message.ContentFormat, 0)}, Payload: []byte("b")})
	select {
	case <-stuck:
	case <-time.After(3 * time.Second):
		t.Fatal("notification not handled")
	}
	for range 40 {
		d.send(d.request(codes.GET, "nothing", nil))
	}
	time.Sleep(100 * time.Millisecond)
	h.rawPeer(t, "other", false).register("other")
}
