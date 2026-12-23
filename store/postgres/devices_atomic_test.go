package postgres_test

import (
	"context"
	"errors"
	"testing"

	"github.com/fiumaralabs/lwm2m/security/oscore"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store"
	"github.com/fiumaralabs/lwm2m/store/memory"
	"github.com/fiumaralabs/lwm2m/store/postgres"
	"github.com/jackc/pgx/v5"
)

func TestDevicesOwnCredentials(t *testing.T) {
	dsn := testDSN(t)
	db, err := postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	other, err := postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	devices := db.Devices()
	security, ok := any(devices).(interface {
		OwnsSecurity(server.SecurityStore) bool
	})
	if !ok {
		t.Fatal("devices do not expose security ownership")
	}
	if !security.OwnsSecurity(db.Security()) || security.OwnsSecurity(other.Security()) || security.OwnsSecurity(server.NewMemorySecurityStore()) || security.OwnsSecurity((*postgres.SecurityStore)(nil)) {
		t.Fatal("incorrect security ownership")
	}
	credentials, ok := any(devices).(interface {
		OwnsOSCORECredentials(store.OSCORECredentials) bool
	})
	if !ok {
		t.Fatal("devices do not expose OSCORE ownership")
	}
	if !credentials.OwnsOSCORECredentials(db.OSCORECredentials()) || credentials.OwnsOSCORECredentials(other.OSCORECredentials()) || credentials.OwnsOSCORECredentials(&memory.OSCORECredentials{}) || credentials.OwnsOSCORECredentials((*postgres.OSCORECredentials)(nil)) {
		t.Fatal("incorrect OSCORE ownership")
	}
}

func TestDevicesDeleteCredentials(t *testing.T) {
	db, err := postgres.OpenDB(testDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	devices, security, creds := db.Devices(), db.Security(), db.OSCORECredentials()
	if _, err := devices.Create("a", store.Device{Endpoint: "device"}); err != nil {
		t.Fatal(err)
	}
	if err := security.Put(server.SecurityInfo{Endpoint: "device", PSKIdentity: "id", PSKKey: []byte{1}}); err != nil {
		t.Fatal(err)
	}
	if _, err := creds.Put("a", "device", oscore.Params{MasterSecret: []byte{1}, SenderID: []byte{2}, RecipientID: []byte{3}}); err != nil {
		t.Fatal(err)
	}
	if _, err := creds.Put("b", "device", oscore.Params{MasterSecret: []byte{4}, SenderID: []byte{5}, RecipientID: []byte{6}}); err != nil {
		t.Fatal(err)
	}
	if err := devices.Delete("missing", "device"); !errors.Is(err, store.ErrDeviceNotFound) {
		t.Fatalf("missing: %v", err)
	}
	if _, ok := security.ByEndpoint("device"); !ok {
		t.Fatal("missing delete removed security")
	}
	if err := devices.Delete("a", "device"); err != nil {
		t.Fatal(err)
	}
	if _, err := devices.Get("a", "device"); !errors.Is(err, store.ErrDeviceNotFound) {
		t.Fatalf("device remains: %v", err)
	}
	if _, ok := security.ByEndpoint("device"); ok {
		t.Fatal("security remains")
	}
	if _, ok := security.ByPSKIdentity("id"); ok {
		t.Fatal("identity remains")
	}
	if _, ok := creds.Get("a", "device"); ok {
		t.Fatal("OSCORE remains")
	}
	if _, ok := creds.Get("b", "device"); !ok {
		t.Fatal("other tenant OSCORE removed")
	}
}

func TestDevicesDeleteRollback(t *testing.T) {
	dsn := testDSN(t)
	db, err := postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	devices, security, creds := db.Devices(), db.Security(), db.OSCORECredentials()
	if _, err := devices.Create("a", store.Device{Endpoint: "device"}); err != nil {
		t.Fatal(err)
	}
	if err := security.Put(server.SecurityInfo{Endpoint: "device", PSKIdentity: "id"}); err != nil {
		t.Fatal(err)
	}
	if _, err := creds.Put("a", "device", oscore.Params{MasterSecret: []byte{1}, SenderID: []byte{2}, RecipientID: []byte{3}}); err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	_, err = conn.Exec(context.Background(), `CREATE FUNCTION fail_oscore_delete() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'injected'; END $$; CREATE TRIGGER fail_oscore_delete BEFORE DELETE ON oscore_credentials FOR EACH ROW EXECUTE FUNCTION fail_oscore_delete()`)
	if err != nil {
		t.Fatal(err)
	}
	if err := devices.Delete("a", "device"); err == nil {
		t.Fatal("delete succeeded despite failure")
	}
	if _, err := devices.Get("a", "device"); err != nil {
		t.Fatalf("device lost: %v", err)
	}
	if _, ok := security.ByEndpoint("device"); !ok {
		t.Fatal("security lost")
	}
	if _, ok := creds.Get("a", "device"); !ok {
		t.Fatal("OSCORE lost")
	}
}

func TestDevicesDeleteAmbiguousSecurity(t *testing.T) {
	db, err := postgres.OpenDB(testDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	devices, security := db.Devices(), db.Security()
	for _, tenant := range []string{"a", "b"} {
		if _, err := devices.Create(tenant, store.Device{Endpoint: "shared"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := security.Put(server.SecurityInfo{Endpoint: "shared", PSKIdentity: "id"}); err != nil {
		t.Fatal(err)
	}
	if err := devices.Delete("a", "shared"); err == nil {
		t.Fatal("ambiguous deletion succeeded")
	}
	if _, err := devices.Get("a", "shared"); err != nil {
		t.Fatalf("device lost: %v", err)
	}
	if _, ok := security.ByEndpoint("shared"); !ok {
		t.Fatal("security lost")
	}
}
