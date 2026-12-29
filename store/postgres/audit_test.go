package postgres_test

import (
	"reflect"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/apiv1"
	"github.com/fiumaralabs/lwm2m/store/postgres"
)

func TestAuditStoreContract(t *testing.T) {
	dsn := testDSN(t)
	db, err := postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	s := db.Devices().Audit()
	a := apiv1.AuditEntry{ID: "same", RequestID: "abc-123", Time: time.Date(2024, 1, 1, 0, 0, 0, 123, time.UTC), Actor: apiv1.AuditActor{Kind: "apikey", ID: "id", Name: "name"}, Action: "create", Resource: "/v1/devices", Status: 201, IP: "127.0.0.1", Summary: map[string]string{"x": "original"}}
	b := a
	b.ID = "second"
	b.Time = a.Time.Add(-time.Hour)
	b.Summary = nil
	wantA := a
	wantA.Summary = map[string]string{"x": "original"}
	if err := s.Append("one", a); err != nil {
		t.Fatal(err)
	}
	a.Summary["x"] = "changed"
	if err := s.Append("two", b); err != nil {
		t.Fatal(err)
	}
	if err := s.Append("one", b); err != nil {
		t.Fatal(err)
	}
	check := func(s apiv1.AuditStore) {
		t.Helper()
		got, err := s.List("one")
		if err != nil || !reflect.DeepEqual(got, []apiv1.AuditEntry{wantA, b}) {
			t.Fatalf("one: %+v, %v", got, err)
		}
		got[0].Summary["x"] = "mutated"
		again, err := s.List("one")
		if err != nil || !reflect.DeepEqual(again, []apiv1.AuditEntry{wantA, b}) {
			t.Fatalf("snapshot: %+v, %v", again, err)
		}
		other, err := s.List("two")
		if err != nil || !reflect.DeepEqual(other, []apiv1.AuditEntry{b}) {
			t.Fatalf("isolation: %+v, %v", other, err)
		}
		empty, err := s.List("missing")
		if err != nil || len(empty) != 0 {
			t.Fatalf("empty: %+v, %v", empty, err)
		}
	}
	check(s)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	check(reopened.Devices().Audit())
}
