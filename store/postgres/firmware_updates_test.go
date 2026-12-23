package postgres_test

import (
	"testing"

	"github.com/fiumaralabs/lwm2m/apiv1"
	"github.com/fiumaralabs/lwm2m/store/postgres"
	"github.com/fiumaralabs/lwm2m/store/storetest"
)

func firmwareUpdates(t *testing.T, db *postgres.DB) apiv1.FirmwareUpdateStore {
	t.Helper()
	p, ok := any(db).(interface {
		FirmwareUpdates() apiv1.FirmwareUpdateStore
	})
	if !ok {
		t.Fatal("PostgreSQL firmware update store not implemented")
	}
	return p.FirmwareUpdates()
}

func TestFirmwareUpdatesContract(t *testing.T) {
	dsn := testDSN(t)
	first := true
	storetest.FirmwareUpdates(t, func() apiv1.FirmwareUpdateStore {
		if !first {
			dsn = testDSN(t)
		}
		first = false
		db, err := postgres.OpenDB(dsn)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		return firmwareUpdates(t, db)
	})
}

func TestFirmwareUpdatesReopen(t *testing.T) {
	dsn := testDSN(t)
	db, err := postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	s := firmwareUpdates(t, db)
	u := apiv1.FirmwareUpdate{ID: "fwu_reopen", Device: "device", Firmware: "firmware"}
	if err := s.Create("tenant", u); err != nil {
		t.Fatal(err)
	}
	if !s.UpdateStatus("tenant", u.ID, "failed") {
		t.Fatal("update failed")
	}
	want, ok := s.Get("tenant", u.ID)
	if !ok {
		t.Fatal("missing update")
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	got, ok := firmwareUpdates(t, db).Get("tenant", u.ID)
	if !ok || got.ID != want.ID || got.Status != "failed" || got.CompletedAt == nil || !got.CreatedAt.Equal(want.CreatedAt) {
		t.Fatalf("reopen: got %+v, want %+v", got, want)
	}
}
