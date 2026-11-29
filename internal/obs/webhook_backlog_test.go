package obs_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/internal/obs"
	"github.com/fiumaralabs/lwm2m/store"
	"github.com/fiumaralabs/lwm2m/store/memory"
	"github.com/fiumaralabs/lwm2m/webhooks"
)

func TestWebhookBacklogMetric(t *testing.T) {
	var counters obs.Counters
	metrics := obs.New(nil, nil, true, &counters)
	check := func(want string) {
		t.Helper()
		text := probe(metrics, http.MethodGet, "/metrics").Body.String()
		for _, line := range []string{"# HELP lwm2m_webhook_backlog ", "# TYPE lwm2m_webhook_backlog gauge\n", "lwm2m_webhook_backlog " + want + "\n"} {
			if !strings.Contains(text, line) {
				t.Errorf("missing %q in %s", line, text)
			}
		}
	}
	check("0")
	var failing atomic.Bool
	failing.Store(true)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if failing.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	defer server.Close()
	events, hooks := &memory.Events{}, &memory.Webhooks{}
	_, err := hooks.Create("a", store.Webhook{ID: "h", URL: server.URL, Status: "active", Types: []string{"*"}, Secret: "whsec_a2V5"}, "")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	d := webhooks.New("a", events, hooks, &memory.Devices{}, webhooks.Options{Now: func() time.Time { return now }, Deliveries: counters.WebhookDeliveries(&memory.WebhookDeliveries{})})
	defer d.Close()
	events.Append("a", "x", "device", nil)
	events.Append("a", "x", "device", nil)
	if err := d.Dispatch(context.Background()); err != nil {
		t.Fatal(err)
	}
	check("2")
	failing.Store(false)
	now = now.Add(time.Second)
	if err := d.Dispatch(context.Background()); err != nil {
		t.Fatal(err)
	}
	check("0")
}

func TestWebhookBacklogAbandonAndClose(t *testing.T) {
	var c obs.Counters
	h := obs.New(nil, nil, true, &c)
	check := func(want string) {
		t.Helper()
		text := probe(h, http.MethodGet, "/metrics").Body.String()
		if !strings.Contains(text, "lwm2m_webhook_backlog "+want+"\n") {
			t.Fatalf("backlog want %s: %s", want, text)
		}
	}
	events, hooks := &memory.Events{}, &memory.Webhooks{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(503) }))
	defer server.Close()
	_, err := hooks.Create("a", store.Webhook{ID: "h", URL: server.URL, Status: "active", Types: []string{"*"}, Secret: "whsec_a2V5"}, "")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	d := webhooks.New("a", events, hooks, &memory.Devices{}, webhooks.Options{Now: func() time.Time { return now }, Deliveries: c.WebhookDeliveries(&memory.WebhookDeliveries{})})
	defer d.Close()
	events.Append("a", "x", "device", nil)
	if err := d.Dispatch(context.Background()); err != nil {
		t.Fatal(err)
	}
	check("1")
	now = now.Add(24 * time.Hour)
	if err := d.Dispatch(context.Background()); err != nil {
		t.Fatal(err)
	}
	check("0")
	events.Append("a", "x", "device", nil)
	if err := d.Dispatch(context.Background()); err != nil {
		t.Fatal(err)
	}
	check("1")
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	check("0")
}

func TestWebhookBacklogInFlight(t *testing.T) {
	var c obs.Counters
	events, hooks := &memory.Events{}, &memory.Webhooks{}
	entered, release := make(chan struct{}), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { close(entered); <-release }))
	defer server.Close()
	_, err := hooks.Create("a", store.Webhook{ID: "h", URL: server.URL, Status: "active", Types: []string{"*"}, Secret: "whsec_a2V5"}, "")
	if err != nil {
		t.Fatal(err)
	}
	d := webhooks.New("a", events, hooks, &memory.Devices{}, webhooks.Options{Deliveries: c.WebhookDeliveries(&memory.WebhookDeliveries{})})
	defer d.Close()
	events.Append("a", "x", "device", nil)
	done := make(chan error, 1)
	go func() { done <- d.Dispatch(context.Background()) }()
	select {
	case <-entered:
	case <-time.After(time.Second):
		close(release)
		t.Fatal("request did not arrive")
	}
	text := probe(obs.New(nil, nil, true, &c), http.MethodGet, "/metrics").Body.String()
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "lwm2m_webhook_backlog 1\n") {
		t.Fatalf("in-flight missing: %s", text)
	}
}

func TestWebhookBacklogRemovedHook(t *testing.T) {
	for _, action := range []string{"deleted", "disabled"} {
		t.Run(action, func(t *testing.T) {
			var c obs.Counters
			events, hooks := &memory.Events{}, &memory.Webhooks{}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(503) }))
			defer server.Close()
			_, err := hooks.Create("a", store.Webhook{ID: "h", URL: server.URL, Status: "active", Types: []string{"*"}, Secret: "whsec_a2V5"}, "")
			if err != nil {
				t.Fatal(err)
			}
			now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			d := webhooks.New("a", events, hooks, &memory.Devices{}, webhooks.Options{Now: func() time.Time { return now }, Deliveries: c.WebhookDeliveries(&memory.WebhookDeliveries{})})
			defer d.Close()
			events.Append("a", "x", "device", nil)
			if err := d.Dispatch(context.Background()); err != nil {
				t.Fatal(err)
			}
			if action == "deleted" {
				err = hooks.Delete("a", "h", store.WebhookMatch{})
			} else {
				status := "disabled"
				_, err = hooks.Patch("a", "h", store.WebhookPatch{Status: &status}, store.WebhookMatch{})
			}
			if err != nil {
				t.Fatal(err)
			}
			now = now.Add(time.Second)
			if err := d.Dispatch(context.Background()); err != nil {
				t.Fatal(err)
			}
			text := probe(obs.New(nil, nil, true, &c), http.MethodGet, "/metrics").Body.String()
			if !strings.Contains(text, "lwm2m_webhook_backlog 0\n") {
				t.Fatalf("%s backlog: %s", action, text)
			}
		})
	}
}
