package postgres_test

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/operations"
	"github.com/fiumaralabs/lwm2m/store"
	"github.com/fiumaralabs/lwm2m/store/postgres"
	"github.com/fiumaralabs/lwm2m/store/storetest"
)

func stateStore(t *testing.T, db *postgres.DB) store.State {
	t.Helper()
	provider, ok := any(db).(interface{ State() store.State })
	if !ok {
		t.Fatal("PostgreSQL state store not implemented")
	}
	return provider.State()
}

func TestStateContract(t *testing.T) {
	db, err := postgres.OpenDB(testDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	storetest.State(t, stateStore(t, db))
}

func TestStateReopen(t *testing.T) {
	dsn := testDSN(t)
	db, err := postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	op := operations.Operation{Tenant: "a", Device: "d", Prefix: "/gateway", Type: "send", Status: operations.Succeeded, CompletedAt: &now, Result: json.RawMessage(`{"values":[{"path":"/3/0/1","type":"string","value":"hello"}]}`)}
	if err := stateStore(t, db).Record(op); err != nil {
		t.Fatal(err)
	}
	before, err := stateStore(t, db).List("a", "d", "/gateway", nil)
	if err != nil || len(before) != 1 {
		t.Fatalf("before close: %+v %v", before, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	after, err := stateStore(t, reopened).List("a", "d", "/gateway", []string{"/3"})
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatalf("after reopen: %+v %v", after, err)
	}
}
