package postgres_test

import (
	"context"
	"errors"
	"testing"
	"time"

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

func TestDevicesDeleteConcurrentSecurityReplace(t *testing.T) {
	testDevicesDeleteConcurrentCredentialReplace(t, false)
}

func TestDevicesDeleteConcurrentOSCOREReplace(t *testing.T) {
	testDevicesDeleteConcurrentCredentialReplace(t, true)
}

func testDevicesDeleteConcurrentCredentialReplace(t *testing.T, useOSCORE bool) {
	t.Helper()
	dsn := testDSN(t)
	db, err := postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Devices().Create("a", store.Device{Endpoint: "device"}); err != nil {
		t.Fatal(err)
	}
	if err := db.Security().Put(server.SecurityInfo{Endpoint: "device", PSKIdentity: "id", PSKKey: []byte{1}}); err != nil {
		t.Fatal(err)
	}
	lockQuery := `SELECT 1 FROM security WHERE endpoint='device' FOR UPDATE`
	updateQuery := `UPDATE security SET psk_key=$1 WHERE endpoint='device'`
	if useOSCORE {
		if _, err := db.OSCORECredentials().Put("a", "device", oscore.Params{MasterSecret: []byte{1}, SenderID: []byte{2}, RecipientID: []byte{3}}); err != nil {
			t.Fatal(err)
		}
		lockQuery = `SELECT 1 FROM oscore_credentials WHERE tenant='a' AND endpoint='device' FOR UPDATE`
		updateQuery = `UPDATE oscore_credentials SET params=$1 WHERE tenant='a' AND endpoint='device'`
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(ctx, lockQuery); err != nil {
		t.Fatal(err)
	}
	observer, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer observer.Close(context.Background())
	done := make(chan error, 1)
	go func() { done <- db.Devices().Delete("a", "device") }()
	for {
		var blocked bool
		if err := observer.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid)))`, conn.PgConn().PID()).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		if blocked {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("delete completed before the security lock was released: %v", err)
		case <-ctx.Done():
			t.Fatal("delete did not wait for the security lock")
		case <-time.After(10 * time.Millisecond):
		}
	}
	if _, err := tx.Exec(ctx, updateQuery, []byte{2}); err != nil {
		t.Fatalf("replace credential: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("delete: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("delete did not finish")
	}
	if _, err := db.Devices().Get("a", "device"); !errors.Is(err, store.ErrDeviceNotFound) {
		t.Fatalf("device remains: %v", err)
	}
	if _, ok := db.Security().ByEndpoint("device"); ok {
		t.Fatal("security remains")
	}
	if useOSCORE {
		if _, ok := db.OSCORECredentials().Get("a", "device"); ok {
			t.Fatal("OSCORE credential remains")
		}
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
