package postgres_test

import (
	"testing"

	"github.com/fiumaralabs/lwm2m/apiv1"
	"github.com/fiumaralabs/lwm2m/store/postgres"
	"github.com/fiumaralabs/lwm2m/store/storetest"
)

func bootstrapSessions(t *testing.T, db *postgres.DB) apiv1.BootstrapSessionStore {
	t.Helper()
	p, ok := any(db).(interface {
		BootstrapSessions() apiv1.BootstrapSessionStore
	})
	if !ok {
		t.Fatal("PostgreSQL bootstrap session store not implemented")
	}
	return p.BootstrapSessions()
}

func TestBootstrapSessionsContract(t *testing.T) {
	dsn := testDSN(t)
	storetest.BootstrapSessions(t, func() apiv1.BootstrapSessionStore {
		db, err := postgres.OpenDB(dsn)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		return bootstrapSessions(t, db)
	})
}

func TestBootstrapSessionsReopen(t *testing.T) {
	dsn := testDSN(t)
	db, err := postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	s := bootstrapSessions(t, db)
	for _, id := range []string{"one", "two"} {
		if err := s.Append("tenant", "device", apiv1.BootstrapSession{ID: id, Kind: "request", Status: "succeeded"}); err != nil {
			t.Fatal(err)
		}
	}
	_, cursor, err := s.ListForDevice("tenant", "device", "", 1)
	if err != nil || cursor == "" {
		t.Fatalf("cursor %q: %v", cursor, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s = bootstrapSessions(t, db)
	got, next, err := s.ListForDevice("tenant", "device", cursor, 1)
	if err != nil || next != "" || len(got) != 1 || got[0].ID != "one" {
		t.Fatalf("reopen: %+v %q %v", got, next, err)
	}
	if err := s.Append("tenant", "device", apiv1.BootstrapSession{ID: "three", Kind: "pack", Status: "succeeded"}); err != nil {
		t.Fatal(err)
	}
	got, _, err = s.ListForDevice("tenant", "device", "", 3)
	if err != nil || len(got) != 3 || got[0].ID != "three" {
		t.Fatalf("append after reopen: %+v %v", got, err)
	}
}
