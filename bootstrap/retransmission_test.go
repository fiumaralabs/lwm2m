package bootstrap

import (
	"net"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/plgd-dev/go-coap/v3/message"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

// lossyRelay forwards datagrams between one client and server. It drops the
// first confirmable request of the server and sends on gap the time until its
// retransmission.
func lossyRelay(t *testing.T, server string) (addr string, gap <-chan time.Duration) {
	t.Helper()
	front, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	back, err := net.Dial("udp4", server)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = front.Close(); _ = back.Close() })
	client := make(chan net.Addr, 1)
	go func() {
		buf := make([]byte, 2048)
		for known := false; ; {
			n, from, err := front.ReadFrom(buf)
			if err != nil {
				return
			}
			if !known {
				client <- from
				known = true
			}
			_, _ = back.Write(buf[:n])
		}
	}()
	gaps := make(chan time.Duration, 1)
	go func() {
		buf := make([]byte, 2048)
		var to net.Addr
		var mid [2]byte
		var dropped time.Time
		for reported := false; ; {
			n, err := back.Read(buf)
			if err != nil {
				return
			}
			if to == nil {
				to = <-client
			}
			if n >= 4 && message.Type(buf[0]>>4&3) == message.Confirmable && buf[1] > 0 && buf[1] < 32 {
				if dropped.IsZero() {
					mid, dropped = [2]byte(buf[2:4]), time.Now()
					continue
				}
				if !reported && [2]byte(buf[2:4]) == mid {
					gaps <- time.Since(dropped)
					reported = true
				}
			}
			_, _ = front.WriteTo(buf[:n], to)
		}
	}()
	return front.LocalAddr().String(), gaps
}

// A lost request of the Bootstrap-Server is sent again after 2-3 s (RFC 7252
// §4.2), not at the next 4 s tick of go-coap, and the session succeeds.
//
// Proves: COAP-01
func TestBootstrapRequestRetransmission(t *testing.T) {
	for _, protected := range []bool{false, true} {
		name := "plain"
		if protected {
			name = "oscore"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			addr, gap := lossyRelay(t, h.udp)
			h.udp = addr
			h.put("lossy", c1("coap://dm.example.com", "lossy", "dm-key-0123456789"))
			if protected {
				cp := clientOSCORE("dev1")
				if err := h.bs.EnableOSCORE().Put("lossy", cp.Reverse()); err != nil {
					t.Fatal(err)
				}
				b, oc := h.oscoreClient("lossy", cp)
				r, err := b.BootstrapRequestWith(func() (*testclient.Response, error) {
					r, err := oc.Do(h.ctx, codes.POST, "/bs", b.BootstrapQuery(nil), nil, nil)
					if err != nil {
						return nil, err
					}
					return &r.Response, nil
				})
				mustCode(t, r, err, codes.Changed)
			} else {
				c := h.client("lossy", testclient.Config{})
				r, err := c.BootstrapRequest(h.ctx, c.BootstrapQuery(nil))
				mustCode(t, r, err, codes.Changed)
			}
			if res := h.result(); res.Err != nil {
				t.Fatal(res.Err)
			}
			if g := <-gap; g < 1900*time.Millisecond || g > 3500*time.Millisecond {
				t.Errorf("retransmitted after %v, want 2-3 s", g)
			}
		})
	}
}
