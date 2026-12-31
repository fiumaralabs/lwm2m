package coap

import (
	"context"
	"fmt"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/internal/conntest"
	"github.com/fiumaralabs/lwm2m/internal/dtlscoap"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/plgd-dev/go-coap/v3/message/codes"
	"github.com/plgd-dev/go-coap/v3/mux"
	"github.com/plgd-dev/go-coap/v3/tcp"
	"github.com/plgd-dev/go-coap/v3/udp"
)

// TLS and WebSockets share the TCP listener's options (serveTCP).
func TestNoConnectionLimit(t *testing.T) {
	h := newHarness(t)
	key := []byte("0123456789abcdef")
	if err := h.srv.Security().Put(server.SecurityInfo{Endpoint: "cap", PSKIdentity: "cap", PSKKey: key}); err != nil {
		t.Fatal(err)
	}
	t.Run("udp", func(t *testing.T) {
		conntest.IgnoresDefaultLimit(t, h.b.ListenUDP, func(a string) (mux.Conn, error) { return udp.Dial(a) })
	})
	t.Run("dtls", func(t *testing.T) {
		conntest.IgnoresDefaultLimit(t,
			func(a string) (net.Addr, error) { return h.b.ListenDTLS(a, DTLSConfig{}) },
			func(a string) (mux.Conn, error) { return dtlscoap.Dial(a, testclient.PSKConfig("cap", key)) })
	})
	t.Run("tcp", func(t *testing.T) {
		conntest.IgnoresDefaultLimit(t, h.b.ListenTCP, func(a string) (mux.Conn, error) { return tcp.Dial(a) })
	})
}

// A listener serves more devices than go-coap's default limit of 4096
// connections (since v3.10.0), and the first, idle device stays reachable.
func TestMoreClientsThanDefaultConnectionLimit(t *testing.T) {
	if testing.Short() || conntest.Race {
		t.Skip("registers over 4096 clients per transport; needs over 5 GB with -race")
	}
	const n = 4096 + 32
	type device interface {
		Set(lwm2m.Path, lwm2m.Value)
		Register(context.Context) (*testclient.Response, error)
		Close() error
	}
	key := []byte("0123456789abcdef")
	for _, tc := range []struct {
		name string
		dial func(h *harness, tcp, ep string) (device, error)
	}{
		{"udp", func(h *harness, _, ep string) (device, error) {
			c := testclient.New(testclient.Config{Endpoint: ep})
			return c, c.Dial(h.addr)
		}},
		{"dtls", func(h *harness, _, ep string) (device, error) {
			c := testclient.New(testclient.Config{Endpoint: ep, PSKIdentity: ep, PSKKey: key})
			return c, c.Dial(h.dtls)
		}},
		{"tcp", func(_ *harness, tcp, ep string) (device, error) {
			c := testclient.NewTCP(testclient.Config{Endpoint: ep})
			return c, c.Dial(tcp, nil)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			tcp, err := h.b.ListenTCP("127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
			defer cancel()
			ep := func(i int) string { return fmt.Sprintf("cap-%d", i) }
			if tc.name == "dtls" {
				// All before the first handshake: a credential change cancels
				// the handshakes in flight.
				for i := range n {
					if err := h.srv.Security().Put(server.SecurityInfo{Endpoint: ep(i), PSKIdentity: ep(i), PSKKey: key}); err != nil {
						t.Fatal(err)
					}
				}
			}
			devices := make([]device, n)
			t.Cleanup(func() {
				for _, d := range devices {
					if d != nil {
						_ = d.Close()
					}
				}
			})
			attempt := func(i int) error {
				d, err := tc.dial(h, tcp.String(), ep(i))
				if err != nil {
					return fmt.Errorf("%s: dial: %w", ep(i), err)
				}
				devices[i] = d
				d.Set(p("/3/0/0"), lwm2m.String("first"))
				rctx, cancel := context.WithTimeout(ctx, 5*time.Second)
				defer cancel()
				if r, err := d.Register(rctx); err != nil || r.Code != codes.Created {
					_ = d.Close()
					return fmt.Errorf("%s: register: %v %v", ep(i), r, err)
				}
				return nil
			}
			// Now and then one of the parallel DTLS handshakes stalls, also
			// with go-coap v3.5.4, so a device tries again. A full listener
			// refuses every attempt.
			register := func(i int) (err error) {
				for range 3 {
					if err = attempt(i); err == nil {
						return nil
					}
					t.Log(err)
				}
				return err
			}
			if err := register(0); err != nil {
				t.Fatal(err)
			}
			next := make(chan int)
			errs := make(chan error, n)
			var wg sync.WaitGroup
			for range 8 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					for i := range next {
						if err := register(i); err != nil {
							errs <- err
						}
					}
				}()
			}
			for i := 1; i < n && len(errs) == 0; i++ {
				next <- i
			}
			close(next)
			wg.Wait()
			if len(errs) > 0 {
				t.Fatalf("%d clients failed, first: %v", len(errs), <-errs)
			}
			for i := range n {
				if _, ok := h.srv.Store().ByEndpoint(ep(i)); !ok {
					t.Fatalf("%s is not registered", ep(i))
				}
			}
			r, err := h.srv.Read(ctx, ep(0), p("/3/0/0"), server.ReadOptions{})
			mustResp(t, r, err, "2.05")
		})
	}
}
