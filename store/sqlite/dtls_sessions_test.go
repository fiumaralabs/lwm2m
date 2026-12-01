package sqlite_test

import (
	"github.com/fiumaralabs/lwm2m/store"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
	"github.com/fiumaralabs/lwm2m/store/storetest"
	"path/filepath"
	"testing"
	"time"
)

func TestDTLSSessions(t *testing.T) {
	storetest.DTLSSessions(t, func() store.DTLSSessionStore {
		d, err := sqlite.Open(filepath.Join(t.TempDir(), "db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = d.Close() })
		return d.DTLSSessions()
	})
}

func TestDTLSSessionsReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	d, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err = d.DTLSSessions().Set(store.DTLSSession{ID: []byte("id"), Secret: []byte("secret"), Identity: "device", Expires: now.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if err = d.Close(); err != nil {
		t.Fatal(err)
	}
	d, err = sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	got, ok, err := d.DTLSSessions().Get([]byte("id"), now)
	if err != nil || !ok || string(got.Secret) != "secret" || got.Identity != "device" {
		t.Fatalf("reopen: ok=%v err=%v", ok, err)
	}
}
