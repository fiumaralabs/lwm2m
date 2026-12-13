package apiv1

import (
	"errors"
	"testing"

	"github.com/fiumaralabs/lwm2m/operations"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store"
	"github.com/fiumaralabs/lwm2m/store/memory"
)

type failOnceNotificationState struct {
	memory.State
	failed bool
}

func (s *failOnceNotificationState) Record(op operations.Operation) error {
	if !s.failed {
		s.failed = true
		return errors.New("injected state failure")
	}
	return s.State.Record(op)
}

func TestNotificationReceiptRetry(t *testing.T) {
	records := &memory.Observations{}
	if err := records.Create("tenant", store.Observation{Tenant: "tenant", ID: "id", Device: "pump", Status: "active"}); err != nil {
		t.Fatal(err)
	}
	events := &memory.Events{}
	d := NewObservationDelivery(nil, records, &failOnceNotificationState{}, events, "tenant")
	ob := &server.Observation{ID: "token", RegistrationID: "reg"}
	d.active["id"] = ob
	n := server.Notification{Registration: &server.Registration{ID: "reg", Endpoint: "pump"}, Observation: ob, Response: &server.Response{}, ReceiptKey: "receipt-1"}
	if err := d.PersistNotification(n); err == nil {
		t.Fatal("first attempt must fail")
	}
	if err := d.PersistNotification(n); err != nil {
		t.Fatal(err)
	}
	got, _, err := events.List("tenant", store.EventFilter{Type: "lwm2m.notification", Limit: 100})
	if err != nil || len(got) != 1 {
		t.Fatalf("retry events = %d, want 1; err=%v", len(got), err)
	}
	n.ReceiptKey = "receipt-2"
	if err := d.PersistNotification(n); err != nil {
		t.Fatal(err)
	}
	got, _, err = events.List("tenant", store.EventFilter{Type: "lwm2m.notification", Limit: 100})
	if err != nil || len(got) != 2 {
		t.Fatalf("distinct-key events = %d, want 2; err=%v", len(got), err)
	}
}
