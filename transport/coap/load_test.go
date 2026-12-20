//go:build load

package coap

import (
	"context"
	"fmt"
	"net"
	"os"
	"runtime"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

func registerLoadClient(ctx context.Context, c *testclient.Client) (*testclient.Response, error) {
	stopClose := context.AfterFunc(ctx, func() { _ = c.Close() })
	defer stopClose()
	return c.Register(ctx)
}

func TestLoadRegistrationDeadline(t *testing.T) {
	blackhole, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer blackhole.Close()
	c := testclient.New(testclient.Config{Endpoint: "deadline", CID: true})
	if err := c.DialDTLS(blackhole.LocalAddr().String(), pskConfig("deadline", []byte("0123456789abcdef"))...); err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := blackhole.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := blackhole.ReadFromUDP(make([]byte, 2048)); err != nil {
		t.Fatalf("waiting for initial handshake: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := registerLoadClient(ctx, c); done <- err }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("registration unexpectedly succeeded")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("registration did not stop after its deadline")
	}
}

func TestLoadRebindStorm(t *testing.T) {
	n := 50
	if v := os.Getenv("LWM2M_LOAD_N"); v != "" {
		var err error
		n, err = strconv.Atoi(v)
		if err != nil || n < 1 {
			t.Fatalf("invalid LWM2M_LOAD_N %q", v)
		}
	}
	start := time.Now()
	var handshakes atomic.Int64
	store := server.NewMemoryStore()
	srv := server.New(server.Config{Store: store, ExpiryCheck: time.Hour})
	b := New(srv, WithDTLSHandshakeCallback(func() { handshakes.Add(1) }))
	t.Cleanup(func() { _ = b.Close(); _ = srv.Close() })
	dc, err := b.DTLSConfig(CertificateModes{})
	if err != nil {
		t.Fatal(err)
	}
	addr, err := b.ListenDTLS("127.0.0.1:0", dc)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	type device struct {
		client                *testclient.Client
		proxy                 *udpProxy
		id, endpoint, oldAddr string
	}
	devices := make([]device, 0, n)
	key := []byte("0123456789abcdef")
	for i := 0; i < n; i++ {
		ep := fmt.Sprintf("rebind-%d", i)
		if err := srv.Security().Put(server.SecurityInfo{Endpoint: ep, PSKIdentity: ep, PSKKey: key}); err != nil {
			t.Fatal(err)
		}
		px := newProxy(t, addr.String())
		c := testclient.New(testclient.Config{Endpoint: ep, CID: true, NoHistory: true})
		t.Cleanup(func() { _ = c.Close() })
		c.Set(lwm2m.MustParsePath("/3/0/0"), lwm2m.String("load"))
		if err := c.DialDTLS(px.Addr(), pskConfig(ep, key)...); err != nil {
			t.Fatal(err)
		}
		regCtx, regCancel := context.WithTimeout(ctx, 5*time.Second)
		r, err := registerLoadClient(regCtx, c)
		regCancel()
		if err != nil || r == nil || r.Code != codes.Created {
			t.Fatalf("register %s: %v %v", ep, r, err)
		}
		reg, ok := store.ByEndpoint(ep)
		if !ok {
			t.Fatalf("missing registration %s", ep)
		}
		devices = append(devices, device{c, px, reg.ID, ep, reg.RemoteAddr().String()})
	}
	before := handshakes.Load()
	if before != int64(n) {
		t.Fatalf("handshakes before storm: got %d want %d", before, n)
	}
	gate := make(chan struct{})
	var wg sync.WaitGroup
	for _, d := range devices {
		wg.Add(1)
		go func(d device) { defer wg.Done(); <-gate; d.proxy.rebind() }(d)
	}
	close(gate)
	wg.Wait()
	gate = make(chan struct{})
	errs := make(chan string, n)
	for _, d := range devices {
		wg.Add(1)
		go func(d device) {
			defer wg.Done()
			<-gate
			r, err := d.client.Update(ctx, []string{"lt=86401"}, nil)
			if err != nil || r == nil || r.Code != codes.Changed {
				errs <- fmt.Sprintf("update %s: %v %v", d.endpoint, r, err)
			}
		}(d)
	}
	close(gate)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	if got := len(store.All()); got != n {
		t.Errorf("registrations after storm: got %d want %d", got, n)
	}
	for _, d := range devices {
		reg, ok := store.ByEndpoint(d.endpoint)
		if !ok {
			t.Errorf("missing registration %s", d.endpoint)
			continue
		}
		if reg.ID != d.id || reg.Lifetime != 86401*time.Second {
			t.Errorf("registration %s changed identity or lost update", d.endpoint)
		}
		if got, want := reg.RemoteAddr().String(), d.proxy.UpstreamAddr(); got != want || got == d.oldAddr {
			t.Errorf("%s address got %s want rebound %s (old %s)", d.endpoint, got, want, d.oldAddr)
		}
	}
	after := handshakes.Load()
	t.Logf("clients=%d duration=%s handshakes_before=%d handshakes_after=%d", n, time.Since(start), before, after)
	if after != before {
		t.Errorf("new handshakes after storm: %d", after-before)
	}
}

func TestLoad(t *testing.T) {
	n := 1000
	if v := os.Getenv("LWM2M_LOAD_N"); v != "" {
		var err error
		n, err = strconv.Atoi(v)
		if err != nil || n < 1 {
			t.Fatalf("invalid LWM2M_LOAD_N %q", v)
		}
	}
	store := server.NewMemoryStore()
	srv := server.New(server.Config{Store: store, ExpiryCheck: time.Hour})
	b := New(srv)
	addr, err := b.ListenUDP("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	clients := make([]*testclient.Client, 0, n)
	t.Cleanup(func() {
		for _, c := range clients {
			_ = c.Close()
		}
		_ = b.Close()
		_ = srv.Close()
	})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	start := time.Now()
	for i := 0; i < n; i++ {
		c := testclient.New(testclient.Config{Endpoint: fmt.Sprintf("load-%d", i), NoHistory: true})
		c.Set(lwm2m.MustParsePath("/3/0/0"), lwm2m.String("load"))
		if err := c.Dial(addr.String()); err != nil {
			t.Fatalf("dial %d: %v", i, err)
		}
		clients = append(clients, c)
		r, err := c.Register(ctx)
		if err != nil || r == nil || r.Code != codes.Created {
			t.Fatalf("register %d: %v %v", i, r, err)
		}
	}
	elapsed := time.Since(start)
	if got := len(store.All()); got != n {
		t.Fatalf("registrations: got %d want %d", got, n)
	}
	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	t.Logf("registered=%d registrations/s=%.2f heap_in_use_bytes=%d duration=%s", n, float64(n)/elapsed.Seconds(), mem.HeapInuse, elapsed)
	start = time.Now()
	var wg sync.WaitGroup
	errs := make(chan string, n)
	gate := make(chan struct{})
	for i, c := range clients {
		wg.Add(1)
		go func(i int, c *testclient.Client) {
			defer wg.Done()
			<-gate
			r, err := c.Update(ctx, []string{"lt=86401"}, nil)
			if err != nil || r == nil || r.Code != codes.Changed {
				errs <- fmt.Sprintf("update %d: %v %v", i, r, err)
			}
		}(i, c)
	}
	close(gate)
	wg.Wait()
	close(errs)
	failed := 0
	for e := range errs {
		failed++
		t.Error(e)
	}
	regs := store.All()
	if len(regs) != n {
		t.Errorf("after wake storm: got %d registrations want %d", len(regs), n)
	}
	seen := make(map[string]bool, n)
	for _, r := range regs {
		seen[r.Endpoint] = true
		if r.Lifetime != 86401*time.Second {
			t.Errorf("lost update for %s: lifetime=%s", r.Endpoint, r.Lifetime)
		}
	}
	for i := 0; i < n; i++ {
		if !seen[fmt.Sprintf("load-%d", i)] {
			t.Errorf("missing registration load-%d", i)
		}
	}
	t.Logf("wake_updates=%d duration=%s failed=%d", n, time.Since(start), failed)
}
