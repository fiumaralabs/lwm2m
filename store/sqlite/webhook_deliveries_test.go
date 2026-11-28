package sqlite_test

import (
	"fmt"
	"path/filepath"
	"sync"
	"testing"

	"github.com/fiumaralabs/lwm2m/store"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
	"github.com/fiumaralabs/lwm2m/store/storetest"
)

func TestWebhookDeliveriesContract(t *testing.T) {
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	storetest.WebhookDeliveries(t, db.Webhooks(), db.WebhookDeliveries())
}

func TestWebhookDeliveriesReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	db, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Webhooks().Create("tenant", store.Webhook{ID: "hook"}, ""); err != nil {
		t.Fatal(err)
	}
	db.WebhookDeliveries().Append("tenant", "hook", store.WebhookDelivery{ID: "first", EventID: "event", Envelope: []byte(`{"x":1}`)})
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	log := db.WebhookDeliveries()
	log.Append("tenant", "hook", store.WebhookDelivery{ID: "second", EventID: "event"})
	page, _, err := log.List("tenant", "hook", "", 10)
	if err != nil || len(page) != 2 || page[0].Attempt != 2 || page[1].Attempt != 1 || string(page[1].Envelope) != `{"x":1}` {
		t.Fatalf("reopen: %+v %v", page, err)
	}
}

// Separate handles exercise SQLite's file-level writer contention.
func TestWebhookDeliveriesConcurrentHandles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	a, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	b, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if _, err := a.Webhooks().Create("tenant", store.Webhook{ID: "hook"}, ""); err != nil {
		t.Fatal(err)
	}
	const total = 400
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < total; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			log := a.WebhookDeliveries()
			if i%2 == 1 {
				log = b.WebhookDeliveries()
			}
			log.Append("tenant", "hook", store.WebhookDelivery{ID: fmt.Sprint(i), EventID: "event"})
		}(i)
	}
	close(start)
	wg.Wait()
	items, next, err := a.WebhookDeliveries().List("tenant", "hook", "", total)
	if err != nil || len(items) != total || next != "" {
		t.Fatalf("got %d/%d deliveries, next=%q, err=%v", len(items), total, next, err)
	}
	ids := make(map[string]bool)
	attempts := make(map[int]bool)
	for _, d := range items {
		if ids[d.ID] || attempts[d.Attempt] || d.Attempt < 1 || d.Attempt > total {
			t.Fatalf("duplicate or invalid delivery: %+v", d)
		}
		ids[d.ID], attempts[d.Attempt] = true, true
	}
	for i := 0; i < total; i++ {
		if !ids[fmt.Sprint(i)] || !attempts[i+1] {
			t.Fatalf("missing delivery %d or attempt %d", i, i+1)
		}
	}
}
