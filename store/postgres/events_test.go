package postgres_test

import (
	"github.com/fiumaralabs/lwm2m/store"
	"github.com/fiumaralabs/lwm2m/store/postgres"
	"github.com/fiumaralabs/lwm2m/store/storetest"
	"reflect"
	"sync"
	"testing"
	"time"
)

func TestEventsContract(t *testing.T) {
	storetest.Events(t, func(t *testing.T) store.Events {
		db, err := postgres.OpenDB(testDSN(t))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		return db.Events()
	})
}

func TestEventsKeyedConcurrentReopen(t *testing.T) {
	dsn := testDSN(t)
	db, err := postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	events := db.Events()
	const n = 12
	results := make([]store.Event, n)
	inserted := make([]bool, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i], inserted[i], errs[i] = events.AppendKeyed("tenant", "kind", "device", "key", []byte(`{"x":1}`))
		}(i)
	}
	wg.Wait()
	count := 0
	for i := range n {
		if errs[i] != nil {
			t.Fatal(errs[i])
		}
		if inserted[i] {
			count++
		}
		if !reflect.DeepEqual(results[0], results[i]) {
			t.Fatal("receipt returned different events")
		}
	}
	if count != 1 {
		t.Fatalf("inserted %d times", count)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	got, fresh, err := db.Events().AppendKeyed("tenant", "other", "other", "key", nil)
	if err != nil || fresh || !reflect.DeepEqual(got, results[0]) {
		t.Fatalf("reopen: %+v fresh=%v err=%v", got, fresh, err)
	}
	other, fresh, err := db.Events().AppendKeyed("other", "kind", "device", "key", nil)
	if err != nil || !fresh || other.Sequence != "000000000000000001" {
		t.Fatalf("other tenant: %+v %v %v", other, fresh, err)
	}
}

func TestEventsRetention(t *testing.T) {
	storetest.EventRetention(t, func(t *testing.T, now *time.Time) (store.Events, store.Settings) {
		db, err := postgres.OpenDB(testDSN(t))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		e := db.Events()
		e.Clock = func() time.Time { return *now }
		return e, db.Settings()
	})
}
