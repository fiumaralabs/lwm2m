//go:build load

package coap

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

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
