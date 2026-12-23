package postgres_test

import (
	"context"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/security/oscore"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store"
	"github.com/fiumaralabs/lwm2m/store/postgres"
	"github.com/jackc/pgx/v5"
)

func TestCredentialSetRollback(t *testing.T) {
	dsn := testDSN(t)
	db, err := postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	d := db.Devices()
	if _, err := d.Create("tenant", store.Device{Endpoint: "dev"}); err != nil {
		t.Fatal(err)
	}
	sets, ok := any(d).(interface {
		PutCredentialSet(string, string, server.SecurityInfo, oscore.Params) (bool, error)
	})
	if !ok {
		t.Fatal("devices do not implement PutCredentialSet")
	}
	sec := server.SecurityInfo{Endpoint: "dev", PSKIdentity: "old", PSKKey: []byte("key")}
	params := oscore.Params{MasterSecret: []byte("0123456789abcdef"), SenderID: []byte{1}, RecipientID: []byte{2}}
	if existed, err := sets.PutCredentialSet("tenant", "dev", sec, params); err != nil || existed {
		t.Fatalf("initial put: %v %v", existed, err)
	}
	snap := any(d).(store.CredentialSnapshots)
	_, generation, _, err := snap.CredentialSnapshot("tenant", "dev")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := db.DTLSSessions().Set(store.DTLSSession{ID: []byte("session"), Secret: []byte("secret"), Identity: "psk:old", Expires: now.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	_, err = conn.Exec(context.Background(), `CREATE FUNCTION fail_set() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'injected'; END $$; CREATE TRIGGER fail_set BEFORE UPDATE ON oscore_credentials FOR EACH ROW EXECUTE FUNCTION fail_set()`)
	if err != nil {
		t.Fatal(err)
	}
	sec.PSKIdentity = "new"
	params.RecipientID = []byte{3}
	if _, err := sets.PutCredentialSet("tenant", "dev", sec, params); err == nil {
		t.Fatal("injected failure accepted")
	}
	got, after, present, err := snap.CredentialSnapshot("tenant", "dev")
	if err != nil || !present || got.PSKIdentity != "old" || after != generation {
		t.Fatal("failed transaction changed credential or generation")
	}
	os, ok := db.OSCORECredentials().Get("tenant", "dev")
	if !ok || len(os.Params.RecipientID) != 1 || os.Params.RecipientID[0] != 2 {
		t.Fatal("failed transaction changed OSCORE")
	}
	if _, ok, err := db.DTLSSessions().Get([]byte("session"), now); err != nil || !ok {
		t.Fatal("failed transaction revoked session")
	}
}
