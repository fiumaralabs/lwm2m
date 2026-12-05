package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/apiv1"
	_ "github.com/fiumaralabs/lwm2m/codec/all"
	"github.com/fiumaralabs/lwm2m/model"
	"github.com/fiumaralabs/lwm2m/security/oscore"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/fiumaralabs/lwm2m/transport/coap"
)

// Exercise the daemon's real SQLite wiring across the commit/invalidation gap.
func TestDaemonSQLiteOSCOREObserveCommitBoundary(t *testing.T) {
	d, err := sqlite.Open(filepath.Join(t.TempDir(), "device.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	notifications := make(chan server.Notification, 4)
	var pauseNotification atomic.Bool
	enteredNotification, releaseNotification := make(chan struct{}), make(chan struct{})
	models := server.NewModels(model.Default())
	s := server.New(server.Config{Security: d.Security(), Schema: models.Schema, Validator: models, RequestTimeout: 5 * time.Second, OnEvent: func(e server.Event) {
		if n, ok := e.(server.Notification); ok {
			if pauseNotification.Load() {
				close(enteredNotification)
				<-releaseNotification
			}
			notifications <- n
		}
	}})
	defer s.Close()
	b := coap.New(s)
	defer b.Close()
	configureDaemonOSCORE(b, d)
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
	committed, release := make(chan struct{}), make(chan struct{})
	pause := false
	api := apiv1.New(apiv1.Options{Devices: d, OSCORECredentials: sqlite.OSCORECredentials(d), Keys: keys, Server: s, InvalidateOSCORE: func(ep string) {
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
		t.Fatal(err)
	}
	select {
	case <-notifications:
	case <-ctx.Done():
		t.Fatal("current notification not delivered")
	}
	// Pause a real notification inside delivery, after its generation check.
	// The concurrent OSCORE-only HTTP replacement must wait for delivery.
	pauseNotification.Store(true)
	c.Set(lwm2m.MustParsePath("/3/0/9"), lwm2m.Integer(98))
	notified := make(chan error, 1)
	go func() { notified <- c.Notify(ctx, req.Token) }()
	select {
	case <-enteredNotification:
	case <-ctx.Done():
		t.Fatal("notification did not enter delivery")
	}
	pause = true
	done := make(chan struct{})
	go func() {
		defer close(done)
		request("PUT", path, `{"oscore":{"masterSecret":"hex:1112131415161718191a1b1c1d1e1f20","senderId":"hex:01","recipientId":"hex:02"}}`, 200)
	}()
	select {
	case <-committed:
		t.Error("OSCORE-only replacement committed while notification barrier held")
	case <-done:
		t.Error("OSCORE-only replacement returned before notification barrier released")
	case <-time.After(150 * time.Millisecond):
	}
	pauseNotification.Store(false)
	close(releaseNotification)
	select {
	case err := <-notified:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("notification did not finish")
	}
	<-notifications
	defer func() { close(release); <-done }()
	select {
	case <-committed:
	case <-ctx.Done():
		t.Fatal("commit not reached")
	}
	c.Set(lwm2m.MustParsePath("/3/0/9"), lwm2m.Integer(42))
	notifyCtx, stop := context.WithTimeout(ctx, time.Second)
	_ = c.Notify(notifyCtx, req.Token)
	stop()
	select {
	case <-notifications:
		t.Error("old-context notification delivered after commit")
	case <-time.After(200 * time.Millisecond):
	}
	if s.KnownObservation(req.Token) {
		t.Error("stale observation remains active")
	}
}
