package sqlite_test

import (
	"path/filepath"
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
