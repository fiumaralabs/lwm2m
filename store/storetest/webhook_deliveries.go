package storetest

import (
	"bytes"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/store"
)

// WebhookDeliveries exercises the common delivery history contract.
func WebhookDeliveries(t *testing.T, hooks store.Webhooks, log store.WebhookDeliveries) {
	t.Helper()
	for _, tenant := range []string{"a", "b"} {
		if _, err := hooks.Create(tenant, store.Webhook{ID: "hook"}, ""); err != nil {
			t.Fatal(err)
		}
	}
	stamp := time.Date(2025, 1, 2, 3, 4, 5, 123, time.UTC)
	status := 503
	envelope := []byte(`{"event":"original"}`)
	log.Append("a", "hook", store.WebhookDelivery{ID: "one", EventID: "event", EventType: "update", Attempt: 99, AttemptedAt: stamp, Status: &status, LatencyMS: 12.5, Error: "failure", Envelope: envelope})
	envelope[0] = 'x'
	status = 200
	log.Append("a", "hook", store.WebhookDelivery{ID: "two", EventID: "event"})
	log.Append("b", "hook", store.WebhookDelivery{ID: "other", EventID: "event"})
	got, err := log.Get("a", "hook", "one")
	if err != nil || got.Attempt != 1 || got.EventType != "update" || !got.AttemptedAt.Equal(stamp) || got.Status == nil || *got.Status != 503 || got.LatencyMS != 12.5 || got.Error != "failure" || !bytes.Equal(got.Envelope, []byte(`{"event":"original"}`)) {
		t.Fatalf("original: %+v %v", got, err)
	}
	got.Envelope[0] = 'x'
	*got.Status = 1
	page, cursor, err := log.List("a", "hook", "", 1)
	if err != nil || len(page) != 1 || page[0].ID != "two" || page[0].Attempt != 2 || cursor == "" {
		t.Fatalf("first page: %+v %q %v", page, cursor, err)
	}
	page, next, err := log.List("a", "hook", cursor, 1)
	if err != nil || len(page) != 1 || page[0].ID != "one" || next != "" || page[0].Envelope[0] != '{' || *page[0].Status != 503 {
		t.Fatalf("second page: %+v %q %v", page, next, err)
	}
	if _, _, err := log.List("b", "hook", cursor, 1); !errors.Is(err, store.ErrWebhookCursor) {
		t.Fatalf("cross tenant cursor: %v", err)
	}
	if _, err := log.Get("b", "hook", "one"); !errors.Is(err, store.ErrWebhookDeliveryNotFound) {
		t.Fatalf("cross tenant get: %v", err)
	}
	if err := hooks.Delete("a", "hook", store.WebhookMatch{Required: true, Tags: []string{"bad"}}); !errors.Is(err, store.ErrWebhookPrecondition) {
		t.Fatalf("precondition: %v", err)
	}
	for i := 0; i < 1000; i++ {
		log.Append("a", "hook", store.WebhookDelivery{ID: fmt.Sprint(i), EventID: "event"})
	}
	if _, err := log.Get("a", "hook", "one"); !errors.Is(err, store.ErrWebhookDeliveryNotFound) {
		t.Fatalf("eviction: %v", err)
	}
	page, _, err = log.List("a", "hook", "", 1)
	if err != nil || len(page) != 1 || page[0].Attempt != 1002 {
		t.Fatalf("attempt after eviction: %+v %v", page, err)
	}
	if err := hooks.Delete("a", "hook", store.WebhookMatch{}); err != nil {
		t.Fatal(err)
	}
	log.Append("a", "hook", store.WebhookDelivery{ID: "late"})
	page, _, err = log.List("a", "hook", "", 1)
	if err != nil || len(page) != 0 {
		t.Fatalf("late: %+v %v", page, err)
	}
	page, _, err = log.List("b", "hook", "", 1)
	if err != nil || len(page) != 1 || page[0].Attempt != 1 {
		t.Fatalf("other tenant: %+v %v", page, err)
	}
	if _, err := hooks.Create("a", store.Webhook{ID: "hook"}, ""); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			log.Append("a", "hook", store.WebhookDelivery{ID: fmt.Sprint(i), EventID: "event"})
		}(i)
	}
	wg.Wait()
	page, _, err = log.List("a", "hook", "", 50)
	if err != nil || len(page) != 40 {
		t.Fatalf("concurrent appends: %d %v", len(page), err)
	}
	for i, d := range page {
		if d.Attempt != 40-i {
			t.Fatalf("attempt at %d: %d", i, d.Attempt)
		}
	}
}
