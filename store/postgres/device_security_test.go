package postgres_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store"
	"github.com/fiumaralabs/lwm2m/store/postgres"
	"github.com/fiumaralabs/lwm2m/store/storetest"
)

func TestDeviceSecurityContract(t *testing.T) {
	db, err := postgres.OpenDB(testDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	storetest.DeviceSecurity(t, db.Devices(), db.Security())
}

func TestDeviceSecurityFault(t *testing.T) {
	db, err := postgres.OpenDB(testDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	devices := db.Devices()
	storetest.DeviceSecurityFault(t, devices, db.Security(), devices.SetDeviceCreateHookForTest)
}

func TestDeviceBootstrapContract(t *testing.T) {
	db, err := postgres.OpenDB(testDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	devices := db.Devices()
	storetest.DeviceBootstrap(t, devices, db.Security(), devices.SetDeviceCreateHookForTest)
}

func TestDeviceSecurityBootstrapReopen(t *testing.T) {
	dsn := testDSN(t)
	db, err := postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	devices := db.Devices()
	ctx := context.Background()
	d := store.Device{Endpoint: "pump"}
	security := server.SecurityInfo{Endpoint: "pump", PSKIdentity: "id", PSKKey: []byte("key")}
	config := json.RawMessage(`{"server":"example"}`)
	devices.SetDeviceCreateHookForTest(func(point string) error {
		if point == "before-commit" {
			return errors.New("injected")
		}
		return nil
	})
	if _, _, err := devices.CreateDeviceWithSecurityAndBootstrap(ctx, "a", "op", "fp", d, security, config); err == nil {
		t.Fatal("commit failure ignored")
	}
	devices.SetDeviceCreateHookForTest(nil)
	if _, err := devices.Get("a", "pump"); !errors.Is(err, store.ErrDeviceNotFound) {
		t.Fatalf("device after rollback: %v", err)
	}
	if _, ok := db.Security().ByEndpoint("pump"); ok {
		t.Fatal("credential after rollback")
	}
	if _, ok, err := devices.GetBootstrapConfig(ctx, "a", "pump"); err != nil || ok {
		t.Fatalf("config after rollback: %v %v", ok, err)
	}
	if _, err := devices.GetDeviceCreate(ctx, "a", "op"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("outcome after rollback: %v", err)
	}
	if _, inserted, err := devices.CreateDeviceWithSecurityAndBootstrap(ctx, "a", "op", "fp", d, security, config); err != nil || !inserted {
		t.Fatalf("create: %v %v", inserted, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Devices().Get("a", "pump"); err != nil {
		t.Fatal(err)
	}
	if got, ok := db.Security().ByPSKIdentity("id"); !ok || string(got.PSKKey) != "key" {
		t.Fatal("credential not persisted")
	}
	if got, ok, err := db.Devices().GetBootstrapConfig(ctx, "a", "pump"); err != nil || !ok || string(got) != string(config) {
		t.Fatalf("config after reopen: %s %v %v", got, ok, err)
	}
	if out, inserted, err := db.Devices().CreateDeviceWithSecurityAndBootstrap(ctx, "a", "op", "fp", d, security, config); err != nil || inserted || out.Status != "committed" {
		t.Fatalf("replay: %+v %v %v", out, inserted, err)
	}
}
