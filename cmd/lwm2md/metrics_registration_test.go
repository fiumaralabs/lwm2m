package main

import (
	"context"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/apiv1"
	"github.com/fiumaralabs/lwm2m/internal/obs"
	"github.com/fiumaralabs/lwm2m/leshanapi"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/fiumaralabs/lwm2m/transport/coap"
)

func TestRegistrationEventMetrics(t *testing.T) {
	scrape := func() map[string]uint64 {
		t.Helper()
		w := httptest.NewRecorder()
		obs.New(nil, nil, true, &obs.Process).ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
		text := w.Body.String()
		if !strings.Contains(text, "# HELP lwm2m_registration_events_total ") || !strings.Contains(text, "# TYPE lwm2m_registration_events_total counter\n") {
			t.Errorf("missing metadata: %s", text)
		}
		values := map[string]uint64{}
		for _, line := range strings.Split(text, "\n") {
			for _, kind := range []string{"register", "update", "deregister", "expired"} {
				prefix := `lwm2m_registration_events_total{kind="` + kind + `"} `
				if strings.HasPrefix(line, prefix) {
					n, err := strconv.ParseUint(strings.TrimPrefix(line, prefix), 10, 64)
					if err != nil {
						t.Fatal(err)
					}
					values[kind] = n
				}
			}
		}
		if strings.Contains(text, "metrics-registration-device") {
			t.Error("device leaked into metrics")
		}
		return values
	}
	before := scrape()
	var clock atomic.Int64
	clock.Store(time.Now().Unix())
	srv, _, executor, dispatcher := newDaemon(server.Config{Now: func() time.Time { return time.Unix(clock.Load(), 0) }, ExpiryCheck: 10 * time.Millisecond}, leshanapi.New(leshanapi.Options{}), apiv1.Keys{})
	defer srv.Close()
	defer executor.Close()
	defer dispatcher.Close()
	binding := coap.New(srv)
	defer binding.Close()
	addr, err := binding.ListenUDP("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	client := testclient.New(testclient.Config{Endpoint: "metrics-registration-device"})
	defer client.Close()
	if err := client.Dial(addr.String()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if r, err := client.Register(ctx); err != nil || r.Code != 65 {
		t.Fatalf("register: %v %v", r, err)
	}
	if r, err := client.Update(ctx, nil, nil); err != nil || r.Code != 68 {
		t.Fatalf("update: %v %v", r, err)
	}
	if r, err := client.Deregister(ctx); err != nil || r.Code != 66 {
		t.Fatalf("deregister: %v %v", r, err)
	}
	after := scrape()
	for _, kind := range []string{"register", "update", "deregister"} {
		if after[kind] != before[kind]+1 {
			t.Errorf("%s: before %d after %d", kind, before[kind], after[kind])
		}
	}
	if after["expired"] != before["expired"] {
		t.Error("unexpected expiry")
	}
	expiring := testclient.New(testclient.Config{Endpoint: "metrics-expiring", Lifetime: 60})
	defer expiring.Close()
	if err := expiring.Dial(addr.String()); err != nil {
		t.Fatal(err)
	}
	if r, err := expiring.Register(ctx); err != nil || r.Code != 65 {
		t.Fatalf("register expiring client: %v %v", r, err)
	}
	clock.Add(61)
	var expired map[string]uint64
	for {
		expired = scrape()
		if expired["expired"] > after["expired"] || ctx.Err() != nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if expired["expired"] != after["expired"]+1 || expired["deregister"] != after["deregister"] {
		t.Errorf("expiry counts: before %v after %v", after, expired)
	}
}
