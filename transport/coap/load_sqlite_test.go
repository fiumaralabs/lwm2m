//go:build load

package coap_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/fiumaralabs/lwm2m/transport/coap"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

func TestLoadSQLiteRegistrations(t *testing.T) {
	n := 100
	if v := os.Getenv("LWM2M_LOAD_N"); v != "" {
		var err error
		n, err = strconv.Atoi(v)
		if err != nil || n < 1 {
			t.Fatalf("invalid LWM2M_LOAD_N %q", v)
		}
	}
	path := filepath.Join(t.TempDir(), "registrations.db")
	db, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	closed := false
	t.Cleanup(func() {
		if !closed {
			_ = db.Close()
		}
	})
	srv := server.New(server.Config{Store: db.Registrations(), ExpiryCheck: time.Hour})
	b := coap.New(srv)
	addr, err := b.ListenUDP("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	clients := make([]*testclient.Client, 0, n)
	stopped := false
	t.Cleanup(func() {
		for _, c := range clients {
			_ = c.Close()
		}
		if !stopped {
			_ = b.Close()
			_ = srv.Close()
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	latencies := make([]time.Duration, 0, n)
	start := time.Now()
	for i := 0; i < n; i++ {
		c := testclient.New(testclient.Config{Endpoint: fmt.Sprintf("sqlite-load-%d", i), NoHistory: true})
		c.Set(lwm2m.MustParsePath("/3/0/0"), lwm2m.String("load"))
		if err := c.Dial(addr.String()); err != nil {
			t.Fatalf("dial %d: %v", i, err)
		}
		clients = append(clients, c)
		begin := time.Now()
		stopClose := context.AfterFunc(ctx, func() { _ = c.Close() })
		r, err := c.Register(ctx)
		stopClose()
		latencies = append(latencies, time.Since(begin))
		if err != nil || r == nil || r.Code != codes.Created {
			t.Fatalf("register %d: %v %v", i, r, err)
		}
	}
	elapsed := time.Since(start)
	sort.Slice(latencies, func(i, j int) bool { return latencies[i] < latencies[j] })
	t.Logf("registered=%d registrations/s=%.2f p50=%s p99=%s duration=%s", n, float64(n)/elapsed.Seconds(), latencies[(n*50+99)/100-1], latencies[(n*99+99)/100-1], elapsed)
	for _, c := range clients {
		_ = c.Close()
	}
	clients = nil
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	if err := srv.Close(); err != nil {
		t.Fatal(err)
	}
	stopped = true
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	closed = true
	db, err = sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store := db.Registrations()
	if got := len(store.All()); got != n {
		t.Errorf("reopened registrations: got %d want %d", got, n)
	}
	for i := 0; i < n; i++ {
		ep := fmt.Sprintf("sqlite-load-%d", i)
		if reg, ok := store.ByEndpoint(ep); !ok || reg.Endpoint != ep {
			t.Errorf("missing reopened registration %s", ep)
		}
	}
}
