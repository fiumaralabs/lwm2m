package postgres_test

import (
	"context"
	"errors"
	"testing"

	"github.com/fiumaralabs/lwm2m/store"
	"github.com/fiumaralabs/lwm2m/store/postgres"
	"github.com/fiumaralabs/lwm2m/store/storetest"
	"github.com/jackc/pgx/v5"
)

func TestDeviceCreatesContract(t *testing.T) {
	storetest.DeviceCreates(t, func(t *testing.T) (store.DeviceCreateStore, store.Devices) {
		db, err := postgres.OpenDB(testDSN(t))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		return db.Devices(), db.Devices()
	})
}

func TestDeviceCreateRollbackAndReopen(t *testing.T) {
	ctx := context.Background()
	dsn := testDSN(t)
	db, err := postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	_, err = conn.Exec(ctx, `ALTER TABLE device_create_outcomes ADD CONSTRAINT reject_test CHECK (operation_id <> 'fail')`)
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = db.Devices().CreateDeviceWithOutcome(ctx, "a", "fail", "hash", store.Device{Endpoint: "rolled-back"})
	if err == nil {
		t.Fatal("expected outcome insertion failure")
	}
	if _, err = db.Devices().Get("a", "rolled-back"); !errors.Is(err, store.ErrDeviceNotFound) {
		t.Fatalf("device survived rollback: %v", err)
	}
	want, _, err := db.Devices().CreateDeviceWithOutcome(ctx, "a", "ok", "hash", store.Device{Endpoint: "persisted"})
	if err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	got, err := db.Devices().GetDeviceCreate(ctx, "a", "ok")
	if err != nil || got != want {
		t.Fatalf("outcome after reopen: %+v %v", got, err)
	}
	if _, err = db.Devices().Get("a", "persisted"); err != nil {
		t.Fatal(err)
	}
}
