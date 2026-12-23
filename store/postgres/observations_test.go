package postgres_test

import (
	"encoding/json"
	"os"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/store"
	"github.com/fiumaralabs/lwm2m/store/postgres"
	"github.com/fiumaralabs/lwm2m/store/storetest"
)

func TestObservationsContract(t *testing.T) {
	if os.Getenv("LWM2M_POSTGRES_TEST_DSN") == "" {
		t.Skip("LWM2M_POSTGRES_TEST_DSN is unset")
	}
	storetest.Observations(t, func() store.Observations {
		db, err := postgres.OpenDB(testDSN(t))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		return db.Observations()
	})
}

func TestObservationsReopen(t *testing.T) {
	dsn := testDSN(t)
	db, err := postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2024, 2, 3, 4, 5, 6, 789, time.UTC)
	v := store.Observation{Tenant: "tenant", ID: "id", Device: "device", Paths: []string{"/3/0"}, Attributes: map[string]json.RawMessage{"pmin": json.RawMessage(`20`)}, Persistent: true, Status: "active", Source: "api", Prefix: "gw", Format: "tlv", Accept: "cbor", EstablishedAt: &at, LastNotificationAt: &at, NotificationCount: 9, Error: json.RawMessage(`{"code":"x"}`)}
	s := db.Observations()
	if err := s.Create("tenant", v); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _, err := s.UpdateDeliveryOnce("tenant", "id", "receipt", func(v *store.Observation) { v.NotificationCount++ })
			if err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if _, err := s.UpdateAttributes("tenant", "id", map[string]json.RawMessage{"pmax": json.RawMessage(`30`)}); err != nil {
		t.Fatal(err)
	}
	if err := s.End("tenant", "id"); err != nil {
		t.Fatal(err)
	}
	before, err := s.Get("tenant", "id")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	after, err := db.Observations().Get("tenant", "id")
	if err != nil || !reflect.DeepEqual(before, after) || after.Status != "ended" || after.NotificationCount != 10 {
		t.Fatalf("reopen: %+v %v", after, err)
	}
	list, err := db.Observations().List("tenant", "device")
	if err != nil || len(list) != 1 || !reflect.DeepEqual(after, list[0]) {
		t.Fatalf("list: %+v %v", list, err)
	}
	_, duplicate, err := db.Observations().UpdateDeliveryOnce("tenant", "id", "receipt", func(v *store.Observation) { v.NotificationCount++ })
	if err != nil || !duplicate {
		t.Fatalf("receipt: %v %v", duplicate, err)
	}
}
