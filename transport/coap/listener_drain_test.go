package coap

import (
	"context"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/internal/dtlscoap"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/plgd-dev/go-coap/v3/mux"
)

func TestGateRejectsAfterShutdownAndHonorsContext(t *testing.T) {
	b := New(server.New(server.Config{}))
	defer b.srv.Close()
	entered, release := make(chan struct{}), make(chan struct{})
	handlerDone := make(chan struct{})
	handler := b.gate(mux.HandlerFunc(func(mux.ResponseWriter, *mux.Message) {
		close(entered)
		<-release
	}))
	go func() { defer close(handlerDone); handler.ServeCOAP(nil, nil) }()
	<-entered
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := b.Shutdown(ctx); err != context.Canceled {
		t.Fatalf("Shutdown: got %v, want canceled", err)
	}
	ran := false
	b.gate(mux.HandlerFunc(func(mux.ResponseWriter, *mux.Message) { ran = true })).ServeCOAP(nil, nil)
	if ran {
		t.Fatal("handler ran after shutdown began")
	}
	close(release)
	<-handlerDone
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := b.ListenUDP("127.0.0.1:0"); err == nil {
		t.Fatal("UDP listener started after shutdown")
	}
	if _, err := b.ListenDTLS("127.0.0.1:0", DTLSConfig{}); err == nil {
		t.Fatal("DTLS listener started after shutdown")
	}
}

func TestDTLSCloseDrainsDeferredWork(t *testing.T) {
	s := server.New(server.Config{})
	defer s.Close()
	key := []byte("0123456789abcdef")
	if err := s.Security().Put(server.SecurityInfo{Endpoint: "device", PSKIdentity: "id", PSKKey: key}); err != nil {
		t.Fatal(err)
	}
	b := New(s)
	entered, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	if err := b.MountDTLS("/deferred", mux.HandlerFunc(func(w mux.ResponseWriter, _ *mux.Message) {
		b.defer_(w.Conn(), func() { close(entered); <-release })
	})); err != nil {
		t.Fatal(err)
	}
	addr, err := b.ListenDTLS("127.0.0.1:0", DTLSConfig{})
	if err != nil {
		t.Fatal(err)
	}
	c, err := dtlscoap.Dial(addr.String(), testclient.PSKConfig("id", key))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	go func() {
		r, err := c.Get(ctx, "/deferred")
		if err == nil {
			c.ReleaseMessage(r)
		}
	}()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("deferred work did not start")
	}
	done := make(chan error, 1)
	go func() { done <- b.Close() }()
	select {
	case err := <-done:
		t.Fatalf("Close returned with deferred work in flight: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	release <- struct{}{}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("Close did not drain deferred work")
	}
}

func TestDTLSCloseDrainsHandler(t *testing.T) {
	s := server.New(server.Config{})
	defer s.Close()
	key := []byte("0123456789abcdef")
	if err := s.Security().Put(server.SecurityInfo{Endpoint: "device", PSKIdentity: "id", PSKKey: key}); err != nil {
		t.Fatal(err)
	}
	b := New(s)
	entered, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	if err := b.MountDTLS("/blocked", mux.HandlerFunc(func(mux.ResponseWriter, *mux.Message) { close(entered); <-release })); err != nil {
		t.Fatal(err)
	}
	addr, err := b.ListenDTLS("127.0.0.1:0", DTLSConfig{})
	if err != nil {
		t.Fatal(err)
	}
	c, err := dtlscoap.Dial(addr.String(), testclient.PSKConfig("id", key))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	go func() {
		r, err := c.Get(ctx, "/blocked")
		if err == nil {
			c.ReleaseMessage(r)
		}
	}()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("handler did not start")
	}
	done := make(chan error, 1)
	go func() { done <- b.Close() }()
	select {
	case err := <-done:
		t.Fatalf("Close returned with handler in flight: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	// The deferred release is replaced here so that Close can finish.
	release <- struct{}{}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("Close did not drain")
	}
}
