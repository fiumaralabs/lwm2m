package postgres_test

import (
	"testing"

	"github.com/fiumaralabs/lwm2m/security/oscore"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store"
	"github.com/fiumaralabs/lwm2m/store/postgres"
)

func TestCredentialGeneration(t *testing.T) {
	db, err := postgres.OpenDB(testDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	d := db.Devices()
	if _, err := d.Create("tenant", store.Device{Endpoint: "dev"}); err != nil {
		t.Fatal(err)
	}
	snap, ok := any(d).(store.CredentialSnapshots)
	if !ok {
		t.Fatal("devices do not implement credential snapshots")
	}
	_, initial, _, err := snap.CredentialSnapshot("tenant", "dev")
	if err != nil {
		t.Fatal(err)
	}
	sec := server.SecurityInfo{Endpoint: "dev", PSKIdentity: "id", PSKKey: []byte("key")}
	if err := db.Security().Put(sec); err != nil {
		t.Fatal(err)
	}
	_, next, present, err := snap.CredentialSnapshot("tenant", "dev")
	if err != nil || !present || next == initial {
		t.Fatalf("insert generation: present=%v changed=%v err=%v", present, next != initial, err)
	}
	if err := db.Security().Put(sec); err != nil {
		t.Fatal(err)
	}
	_, replaced, _, err := snap.CredentialSnapshot("tenant", "dev")
	if err != nil || replaced == next {
		t.Fatalf("replace generation unchanged: %v", err)
	}
	if _, _, err := db.Security().Remove("dev"); err != nil {
		t.Fatal(err)
	}
	_, removed, present, err := snap.CredentialSnapshot("tenant", "dev")
	if err != nil || present || removed == replaced {
		t.Fatalf("remove generation: present=%v changed=%v err=%v", present, removed != replaced, err)
	}
	if err := d.Delete("tenant", "dev"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Create("tenant", store.Device{Endpoint: "dev"}); err != nil {
		t.Fatal(err)
	}
	_, recreated, _, err := snap.CredentialSnapshot("tenant", "dev")
	if err != nil || recreated == removed {
		t.Fatalf("recreated generation unchanged: %v", err)
	}
	params := oscore.Params{MasterSecret: []byte("0123456789abcdef"), SenderID: []byte{1}, RecipientID: []byte{2}}
	if _, err := db.OSCORECredentials().Put("tenant", "dev", params); err != nil {
		t.Fatal(err)
	}
	got, osgen, present, err := d.OSCORECredentialSnapshot("tenant", "dev")
	if err != nil || !present || osgen == recreated || len(got.RecipientID) != 1 || got.RecipientID[0] != 2 {
		t.Fatalf("OSCORE snapshot: %v %v", present, err)
	}
	if !db.OSCORECredentials().Delete("tenant", "dev") {
		t.Fatal("OSCORE delete failed")
	}
	_, after, present, err := d.OSCORECredentialSnapshot("tenant", "dev")
	if err != nil || present || after == osgen {
		t.Fatalf("OSCORE removal generation: %v %v", present, err)
	}
}
