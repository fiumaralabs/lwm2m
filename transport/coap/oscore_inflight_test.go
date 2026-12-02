package coap

import (
	"context"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/testclient"
)

// udpGate forwards real datagrams but can hold the next client response.
func udpGate(t *testing.T, target string) (string, *atomic.Bool, <-chan struct{}, chan<- struct{}) {
	t.Helper()
	client, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	upstream, err := net.Dial("udp", target)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var addr net.Addr
	var armed atomic.Bool
	held, release := make(chan struct{}, 1), make(chan struct{})
	t.Cleanup(func() { _ = client.Close(); _ = upstream.Close() })
	go func() {
		buf := make([]byte, 65535)
		for {
			n, a, err := client.ReadFrom(buf)
			if err != nil {
				return
			}
			mu.Lock()
			addr = a
			mu.Unlock()
			if armed.CompareAndSwap(true, false) {
				held <- struct{}{}
				<-release
			}
			_, _ = upstream.Write(buf[:n])
		}
	}()
	go func() {
		buf := make([]byte, 65535)
		for {
			n, err := upstream.Read(buf)
			if err != nil {
				return
			}
			mu.Lock()
			a := addr
			mu.Unlock()
			if a != nil {
				_, _ = client.WriteTo(buf[:n], a)
			}
		}
	}()
	return client.LocalAddr().String(), &armed, held, release
}

func TestOSCOREInFlightResponseRevoked(t *testing.T) {
	for _, mutation := range []string{"remove", "replace"} {
		t.Run(mutation, func(t *testing.T) {
			h := newHarness(t)
			o := h.b.EnableOSCORE()
			cp := clientParams("old")
			if err := o.Put("pump", cp.Reverse()); err != nil {
				t.Fatal(err)
			}
			addr, armed, held, release := udpGate(t, h.addr)
			var releaseOnce sync.Once
			defer releaseOnce.Do(func() { close(release) })
			h.addr = addr
			c := h.oscoreDevice(testclient.Config{Endpoint: "pump"}, cp)
			r, err := c.Register(h.ctx)
			oscoreCode(t, r, err, "2.01", true)
			c.SetLocation(r.Location[1])
			armed.Store(true)
			type result struct {
				resp *server.Response
				err  error
			}
			results := make(chan result, 1)
			ctx, cancel := context.WithTimeout(h.ctx, 5*time.Second)
			defer cancel()
			go func() {
				resp, err := h.srv.Read(ctx, "pump", p("/3/0/0"), server.ReadOptions{})
				results <- result{resp, err}
			}()
			select {
			case <-held:
			case <-ctx.Done():
				t.Fatal("protected response not received by UDP gate")
			}
			if mutation == "remove" {
				if !o.Remove("pump") {
					t.Fatal("context not removed")
				}
			} else if err := o.Put("pump", clientParams("new").Reverse()); err != nil {
				t.Fatal(err)
			}
			releaseOnce.Do(func() { close(release) })
			select {
			case got := <-results:
				if got.err == nil {
					t.Fatalf("revoked response delivered: %+v", got.resp)
				}
			case <-ctx.Done():
				t.Fatal("exchange did not return after response")
			}
		})
	}
}
