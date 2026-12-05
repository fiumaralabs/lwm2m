package coap_test

import (
	"context"
	"crypto/sha256"
	"fmt"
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
	"github.com/fiumaralabs/lwm2m/store/memory"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/fiumaralabs/lwm2m/transport/coap"
)

// The callback pauses after the credential store has committed but before
// the existing live-context invalidation. The notification must not cross
// that boundary under the old security context.
func TestOSCOREObserveCredentialCommitBoundary(t *testing.T) {
	for _, mutation := range []string{"replace", "same", "delete", "interleaved"} {
		t.Run(mutation, func(t *testing.T) {
			notifications := make(chan server.Notification, 4)
			models := server.NewModels(model.Default())
			devices := &memory.Devices{}
			s := server.New(server.Config{Security: devices.Security(), Schema: models.Schema, Validator: models, RequestTimeout: 5 * time.Second, OnEvent: func(e server.Event) {
				if n, ok := e.(server.Notification); ok {
					notifications <- n
				}
			}})
			defer s.Close()
			b := coap.New(s)
			defer b.Close()
			live := b.EnableOSCORE()
			devices.CredentialCommitBarrier = live
			snapshotReached, snapshotRelease := make(chan struct{}), make(chan struct{})
			var pauseSnapshot atomic.Bool
			var releaseSnapshot sync.Once
			defer releaseSnapshot.Do(func() { close(snapshotRelease) })
			live.CredentialSnapshot = func(endpoint string) (oscore.Params, [16]byte, bool, error) {
				p, gen, ok, err := devices.OSCORECredentialSnapshot("default", endpoint)
				if pauseSnapshot.CompareAndSwap(true, false) {
					close(snapshotReached)
					<-snapshotRelease
				}
				return p, gen, ok, err
			}
			addr, err := b.ListenUDP("127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			hash := sha256.Sum256([]byte("lwm_test_secret"))
			keys, err := apiv1.LoadKeys(strings.NewReader(fmt.Sprintf("key_test sha256:%x admin\n", hash)))
			if err != nil {
				t.Fatal(err)
			}
			committed, release := make(chan struct{}), make(chan struct{})
			var pause bool
			var once sync.Once
			defer once.Do(func() { close(release) })
			api := apiv1.New(apiv1.Options{Devices: devices, Keys: keys, Server: s, InvalidateOSCORE: func(ep string) {
				if pause {
					close(committed)
					<-release
				}
				live.Remove(ep)
			}})
			request := func(method, path, body string, want int) {
				t.Helper()
				req := httptest.NewRequest(method, path, strings.NewReader(body))
				req.Header.Set("Authorization", "Bearer lwm_test_secret")
				w := httptest.NewRecorder()
				api.ServeHTTP(w, req)
				if w.Code != want {
					t.Errorf("%s: %d %s", method, w.Code, w.Body.String())
				}
			}
			path := "/v1/devices/pump/credentials"
			request("POST", "/v1/devices", `{"endpoint":"pump"}`, 201)
			request("PUT", path, `{"oscore":{"masterSecret":"hex:0102030405060708090a0b0c0d0e0f10","senderId":"hex:01","recipientId":"hex:02"}}`, 201)
			cp := oscore.Params{MasterSecret: []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}, SenderID: []byte{2}, RecipientID: []byte{1}}
			if err := live.Put("pump", cp.Reverse()); err != nil {
				t.Fatal(err)
			}
			osc, err := oscore.New(cp)
			if err != nil {
				t.Fatal(err)
			}
			c := testclient.NewOSCORE(testclient.Config{Endpoint: "pump"}, osc)
			defer c.Close()
			c.Set(lwm2m.MustParsePath("/1/0/0"), lwm2m.Integer(1))
			c.Set(lwm2m.MustParsePath("/1/0/1"), lwm2m.Integer(86400))
			c.Set(lwm2m.MustParsePath("/1/0/7"), lwm2m.String("U"))
			c.Set(lwm2m.MustParsePath("/3/0/9"), lwm2m.Integer(100))
			if err := c.Dial(addr.String()); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			defer cancel()
			r, err := c.Register(ctx)
			if err != nil || r.Code != 65 || !r.Protected {
				t.Fatalf("register: %+v %v", r, err)
			}
			ob, _, err := s.Observe(ctx, "pump", lwm2m.MustParsePath("/3/0/9"), server.ObserveOptions{})
			if err != nil || ob == nil {
				t.Fatalf("observe: %v", err)
			}
			req, _ := c.LastRequest()
			c.Set(lwm2m.MustParsePath("/3/0/9"), lwm2m.Integer(99))
			if err := c.Notify(ctx, req.Token); err != nil {
				t.Fatalf("current notification: %v", err)
			}
			select {
			case <-notifications:
			case <-ctx.Done():
				t.Fatal("current notification not delivered")
			}
			if mutation == "interleaved" {
				pauseSnapshot.Store(true)
				c.Set(lwm2m.MustParsePath("/3/0/9"), lwm2m.Integer(42))
				notifyDone := make(chan struct{})
				go func() { defer close(notifyDone); _ = c.Notify(ctx, req.Token) }()
				select {
				case <-snapshotReached:
				case <-ctx.Done():
					t.Fatal("notification did not reach snapshot")
				}
				commitDone := make(chan struct{})
				go func() {
					defer close(commitDone)
					if _, err := devices.DeleteCredentialSet("default", "pump"); err != nil {
						t.Errorf("commit: %v", err)
					}
				}()
				select {
				case <-commitDone:
					t.Error("credential commit completed while old notification was paused")
				case <-time.After(150 * time.Millisecond):
				}
				releaseSnapshot.Do(func() { close(snapshotRelease) })
				select {
				case <-commitDone:
				case <-ctx.Done():
					t.Fatal("commit did not complete")
				}
				select {
				case <-notifications:
				default:
					t.Error("paused notification was not delivered before commit")
				}
				<-notifyDone
				c.Set(lwm2m.MustParsePath("/3/0/9"), lwm2m.Integer(41))
				notifyCtx, stop := context.WithTimeout(ctx, 200*time.Millisecond)
				_ = c.Notify(notifyCtx, req.Token)
				stop()
				select {
				case <-notifications:
					t.Error("old-generation notification delivered after commit")
				default:
				}
				return
			}
			pause = true
			done := make(chan struct{})
			go func() {
				defer close(done)
				if mutation == "delete" {
					request("DELETE", path, "", 204)
				} else if mutation == "same" {
					request("PUT", path, `{"oscore":{"masterSecret":"hex:0102030405060708090a0b0c0d0e0f10","senderId":"hex:01","recipientId":"hex:02"}}`, 200)
				} else {
					request("PUT", path, `{"oscore":{"masterSecret":"hex:1112131415161718191a1b1c1d1e1f20","senderId":"hex:01","recipientId":"hex:02"}}`, 200)
				}
			}()
			select {
			case <-committed:
			case <-ctx.Done():
				t.Fatal("credential commit not reached")
			}
			c.Set(lwm2m.MustParsePath("/3/0/9"), lwm2m.Integer(42))
			notifyCtx, stop := context.WithTimeout(ctx, time.Second)
			defer stop()
			_ = c.Notify(notifyCtx, req.Token)
			select {
			case n := <-notifications:
				t.Errorf("old-context notification delivered after credential commit: %+v", n.Response)
			case <-time.After(200 * time.Millisecond):
			}
			if s.KnownObservation(req.Token) {
				t.Error("stale observation still active after old notification")
			}
			once.Do(func() { close(release) })
			<-done
		})
	}
}
