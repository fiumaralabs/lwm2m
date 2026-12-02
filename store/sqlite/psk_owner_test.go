package sqlite_test

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
)

func TestPSKOwnerSnapshot(t *testing.T) {
	d, err := sqlite.Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	sec := server.SecurityInfo{Endpoint: "device", PSKIdentity: "identity", PSKKey: []byte("key")}
	if err := d.Security().Put(sec); err != nil {
		t.Fatal(err)
	}
	if _, _, _, ok, err := d.PSKOwnerSnapshot("identity"); err != nil || ok {
		t.Fatalf("legacy: ok=%v err=%v", ok, err)
	}
	if _, err := d.Create("tenant", store.Device{Endpoint: "device"}); err != nil {
		t.Fatal(err)
	}
	tenant, got, generation, ok, err := d.PSKOwnerSnapshot("identity")
	if err != nil || !ok || tenant != "tenant" || got.Endpoint != "device" || string(got.PSKKey) != "key" || generation == [16]byte{} {
		t.Fatalf("bound: tenant=%q credential=%+v generation=%x ok=%v err=%v", tenant, got, generation, ok, err)
	}
	e := store.DTLSSession{ID: []byte("session"), Secret: []byte("secret"), Identity: "psk:identity", Expires: time.Now().Add(time.Hour)}
	if ok, err := d.DTLSSessions().SetBound(tenant, got.Endpoint, generation, e); err != nil || !ok {
		t.Fatalf("bound write: ok=%v err=%v", ok, err)
	}
	if err := d.Security().Put(sec); err != nil {
		t.Fatal(err)
	}
	if ok, err := d.DTLSSessions().SetBound(tenant, got.Endpoint, generation, e); err != nil || ok {
		t.Fatalf("stale write: ok=%v err=%v", ok, err)
	}
	if _, ok, err := d.DTLSSessions().GetBound(e.ID, time.Now()); err != nil || ok {
		t.Fatalf("stale read: ok=%v err=%v", ok, err)
	}
	if _, err := d.Create("other", store.Device{Endpoint: "device"}); err != nil {
		t.Fatal(err)
	}
	if _, _, _, ok, err := d.PSKOwnerSnapshot("identity"); err != nil || ok {
		t.Fatalf("ambiguous: ok=%v err=%v", ok, err)
	}
	if _, _, _, ok, err := d.PSKOwnerSnapshot("missing"); err != nil || ok {
		t.Fatalf("missing: ok=%v err=%v", ok, err)
	}
}
