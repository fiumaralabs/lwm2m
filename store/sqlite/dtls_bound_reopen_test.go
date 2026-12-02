package sqlite_test

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
)

func TestDTLSBoundReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	d, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Create("tenant", store.Device{Endpoint: "device"}); err != nil {
		t.Fatal(err)
	}
	if err := d.Security().Put(server.SecurityInfo{Endpoint: "device", PSKIdentity: "device", PSKKey: []byte("key")}); err != nil {
		t.Fatal(err)
	}
	_, gen, ok, err := d.CredentialSnapshot("tenant", "device")
	if err != nil || !ok {
		t.Fatalf("snapshot: %v %v", ok, err)
	}
	e := store.DTLSSession{ID: []byte("id"), Secret: []byte("secret"), Identity: "psk:device", Expires: time.Now().Add(time.Hour)}
	if ok, err := d.DTLSSessions().SetBound("tenant", "device", gen, e); err != nil || !ok {
		t.Fatalf("write: %v %v", ok, err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	d, err = sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, ok, err := d.DTLSSessions().GetBound(e.ID, time.Now()); err != nil || !ok {
		t.Fatalf("reopen read: %v %v", ok, err)
	}
	if err := d.Security().Put(server.SecurityInfo{Endpoint: "device", PSKIdentity: "device", PSKKey: []byte("key")}); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := d.DTLSSessions().GetBound(e.ID, time.Now()); err != nil || ok {
		t.Fatalf("revoked read: %v %v", ok, err)
	}
	if ok, err := d.DTLSSessions().SetBound("tenant", "device", gen, e); err != nil || ok {
		t.Fatalf("stale write: %v %v", ok, err)
	}
}
