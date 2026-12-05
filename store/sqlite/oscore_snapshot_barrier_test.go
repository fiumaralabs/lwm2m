package sqlite_test

import (
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/security/oscore"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
)

func TestOSCORECredentialSnapshotAndCommitBarrier(t *testing.T) {
	d, err := sqlite.Open(filepath.Join(t.TempDir(), "credentials.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	configure, ok := any(d).(interface {
		SetCredentialCommitBarrier(store.CredentialCommitBarrier)
	})
	if !ok {
		t.Fatal("SQLite lacks credential commit barrier")
	}
	var barrier sync.Mutex
	configure.SetCredentialCommitBarrier(&barrier)
	snapshots, ok := any(d).(interface {
		OSCORECredentialSnapshot(string, string) (oscore.Params, [16]byte, bool, error)
	})
	if !ok {
		t.Fatal("SQLite lacks atomic OSCORE credential snapshot")
	}
	if _, err := d.Create("t", store.Device{Endpoint: "e"}); err != nil {
		t.Fatal(err)
	}
	p := oscore.Params{MasterSecret: []byte("0123456789abcdef"), SenderID: []byte{1}, RecipientID: []byte{2}}
	barrier.Lock()
	done := make(chan struct{})
	go func() { defer close(done); _, _ = d.DeleteCredentialSet("t", "e") }()
	select {
	case <-done:
		t.Error("credential mutation bypassed barrier")
	case <-time.After(100 * time.Millisecond):
	}
	barrier.Unlock()
	<-done
	if _, err := d.PutCredentialSet("t", "e", server.SecurityInfo{Endpoint: "e", PSKIdentity: "id", PSKKey: []byte("key")}, p); err != nil {
		t.Fatal(err)
	}
	got, g, exists, err := snapshots.OSCORECredentialSnapshot("t", "e")
	if err != nil || !exists || string(got.MasterSecret) != string(p.MasterSecret) {
		t.Fatalf("snapshot: %+v %v %v", got, exists, err)
	}
	if _, err := d.DeleteCredentialSet("t", "e"); err != nil {
		t.Fatal(err)
	}
	_, next, exists, err := snapshots.OSCORECredentialSnapshot("t", "e")
	if err != nil || exists || next == g {
		t.Fatalf("deleted snapshot: %v %v", exists, err)
	}
}
