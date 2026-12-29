package postgres_test

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/security/oscore"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store"
	"github.com/fiumaralabs/lwm2m/store/postgres"
)

func TestCredentialMutationsRespectCommitBarrier(t *testing.T) {
	db, err := postgres.OpenDB(testDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	d := db.Devices()
	setter, ok := any(d).(interface {
		SetCredentialCommitBarrier(store.CredentialCommitBarrier)
	})
	if !ok {
		t.Fatal("devices lack credential commit barrier")
	}
	if _, err := d.Create("t", store.Device{Endpoint: "e"}); err != nil {
		t.Fatal(err)
	}
	p := oscore.Params{MasterSecret: []byte("0123456789abcdef"), SenderID: []byte{1}, RecipientID: []byte{2}}
	sec := server.SecurityInfo{Endpoint: "e", PSKIdentity: "id", PSKKey: []byte("key")}
	creds := db.OSCORECredentials()
	ops := []struct {
		name string
		run  func() error
	}{
		{"put-set", func() error { _, err := d.PutCredentialSet("t", "e", sec, p); return err }},
		{"delete-set", func() error {
			deleted, err := d.DeleteCredentialSet("t", "e")
			if err != nil {
				return err
			}
			if !deleted {
				return fmt.Errorf("credential set not deleted")
			}
			return nil
		}},
		{"put-oscore", func() error { _, err := creds.Put("t", "e", p); return err }},
		{"delete-oscore", func() error {
			if !creds.Delete("t", "e") {
				return fmt.Errorf("OSCORE credential not deleted")
			}
			return nil
		}},
		{"put-oscore-again", func() error { _, err := creds.Put("t", "e", p); return err }},
		{"delete-device", func() error { return d.Delete("t", "e") }},
	}
	var barrier sync.Mutex
	setter.SetCredentialCommitBarrier(&barrier)
	for _, op := range ops {
		t.Run(op.name, func(t *testing.T) {
			barrier.Lock()
			started := make(chan struct{})
			done := make(chan error, 1)
			go func() { close(started); done <- op.run() }()
			<-started
			select {
			case err := <-done:
				barrier.Unlock()
				t.Fatalf("mutation bypassed barrier: %v", err)
			case <-time.After(150 * time.Millisecond):
			}
			barrier.Unlock()
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("mutation did not finish after release")
			}
		})
	}
	setter.SetCredentialCommitBarrier(nil)
	if _, err := d.Create("t", store.Device{Endpoint: "e"}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.PutCredentialSet("t", "e", sec, p); err != nil {
		t.Fatal(err)
	}
	if _, err := creds.Put("t", "e", p); err != nil {
		t.Fatal(err)
	}
	if !creds.Delete("t", "e") {
		t.Fatal("nil barrier OSCORE delete failed")
	}
}
