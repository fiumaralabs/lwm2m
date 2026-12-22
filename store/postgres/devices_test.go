package postgres_test

import (
	"sync"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/store"
	"github.com/fiumaralabs/lwm2m/store/postgres"
	"github.com/fiumaralabs/lwm2m/store/storetest"
)

func TestDevicesContract(t *testing.T) {
	t.Run("conformance", func(t *testing.T) {
		storetest.Devices(t, func(t *testing.T) store.Devices {
			db, err := postgres.OpenDB(testDSN(t))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			return db.Devices()
		})
	})
}

func TestDevicesConcurrentSeenAndReopen(t *testing.T) {
	dsn := testDSN(t)
	db, err := postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	s := db.Devices()
	if _, err := s.Create("tenant", store.Device{Endpoint: "device", Labels: map[string]string{"site": "one"}}); err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(i int) { defer wg.Done(); s.Seen("tenant", "device", base.Add(time.Duration(i)*time.Second)) }(i)
	}
	wg.Wait()
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	got, err := db.Devices().Get("tenant", "device")
	if err != nil || got.LastSeenAt == nil || !got.LastSeenAt.Equal(base.Add(19*time.Second)) || got.Labels["site"] != "one" {
		t.Fatalf("reopen: device=%+v err=%v", got, err)
	}
}
