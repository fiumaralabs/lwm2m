package coap_test

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/apiv1"
	_ "github.com/fiumaralabs/lwm2m/codec/all"
	"github.com/fiumaralabs/lwm2m/model"
	"github.com/fiumaralabs/lwm2m/security/oscore"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/fiumaralabs/lwm2m/transport/coap"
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
	for _, mutation := range []string{"delete", "replace"} {
		t.Run(mutation, func(t *testing.T) {
			models := server.NewModels(model.Default())
			s := server.New(server.Config{Schema: models.Schema, Validator: models, RequestTimeout: 5 * time.Second})
			defer s.Close()
			b := coap.New(s)
			defer b.Close()
			live := b.EnableOSCORE()
			addr, err := b.ListenUDP("127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			hash := sha256.Sum256([]byte("lwm_test_secret"))
			keys, err := apiv1.LoadKeys(strings.NewReader(fmt.Sprintf("key_test sha256:%x admin\n", hash)))
			if err != nil {
				t.Fatal(err)
			}
			api := apiv1.New(apiv1.Options{Keys: keys, Server: s, InvalidateOSCORE: func(ep string) { live.Remove(ep) }})
			request := func(method, path, body string, want int) {
				t.Helper()
				req := httptest.NewRequest(method, path, strings.NewReader(body))
				req.Header.Set("Authorization", "Bearer lwm_test_secret")
				w := httptest.NewRecorder()
				api.ServeHTTP(w, req)
				if w.Code != want {
					t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body.String())
				}
			}
			path := "/v1/devices/pump/credentials"
			request("POST", "/v1/devices", `{"endpoint":"pump"}`, 201)
			request("PUT", path, `{"oscore":{"masterSecret":"hex:0102030405060708090a0b0c0d0e0f10","senderId":"hex:01","recipientId":"hex:02"}}`, 201)
			cp := oscore.Params{MasterSecret: []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}, SenderID: []byte{2}, RecipientID: []byte{1}}
			if err := live.Put("pump", cp.Reverse()); err != nil {
				t.Fatal(err)
			}
			gate, armed, held, release := udpGate(t, addr.String())
			var releaseOnce sync.Once
			defer releaseOnce.Do(func() { close(release) })
			osc, err := oscore.New(cp)
			if err != nil {
				t.Fatal(err)
			}
			c := testclient.NewOSCORE(testclient.Config{Endpoint: "pump"}, osc)
			c.Set(lwm2m.MustParsePath("/1/0/0"), lwm2m.Integer(1))
			c.Set(lwm2m.MustParsePath("/1/0/1"), lwm2m.Integer(86400))
			c.Set(lwm2m.MustParsePath("/1/0/7"), lwm2m.String("U"))
			c.Set(lwm2m.MustParsePath("/3/0/0"), lwm2m.String("Open Mobile Alliance"))
			if err := c.Dial(gate); err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			r, err := c.Register(ctx)
			if err != nil || r.Code != 65 || !r.Protected {
				t.Fatalf("register: %+v %v", r, err)
			}
			c.SetLocation(r.Location[1])
			armed.Store(true)
			type result struct {
				resp *server.Response
				err  error
			}
			results := make(chan result, 1)
			go func() {
				resp, err := s.Read(ctx, "pump", lwm2m.MustParsePath("/3/0/0"), server.ReadOptions{})
				results <- result{resp, err}
			}()
			select {
			case <-held:
			case <-ctx.Done():
				t.Fatal("protected response not received by UDP gate")
			}
			if mutation == "delete" {
				request("DELETE", path, "", 204)
			} else {
				request("PUT", path, `{"oscore":{"masterSecret":"hex:1112131415161718191a1b1c1d1e1f20","senderId":"hex:01","recipientId":"hex:02"}}`, 200)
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
