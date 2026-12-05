package sqlite_test

import (
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/security/oscore"
	"github.com/fiumaralabs/lwm2m/store"
	"github.com/fiumaralabs/lwm2m/store/memory"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
)

func TestStandaloneOSCOREMutationsRespectBarrier(t *testing.T) {
	for _, backend := range []string{"memory", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			var barrier sync.Mutex
			var devices store.Devices
			var creds store.OSCORECredentials
			if backend == "memory" {
				d := &memory.Devices{CredentialCommitBarrier: &barrier}
				devices, creds = d, d.OSCORECredentials()
			} else {
				d, err := sqlite.Open(filepath.Join(t.TempDir(), "device.db"))
				if err != nil {
					t.Fatal(err)
				}
				defer d.Close()
				d.SetCredentialCommitBarrier(&barrier)
				devices, creds = d, sqlite.OSCORECredentials(d)
			}
			if _, err := devices.Create("t", store.Device{Endpoint: "e"}); err != nil {
				t.Fatal(err)
			}
			p := oscore.Params{MasterSecret: []byte("0123456789abcdef"), SenderID: []byte{1}, RecipientID: []byte{2}}
			for _, op := range []struct {
				name string
				run  func() error
			}{
				{"put", func() error { _, err := creds.Put("t", "e", p); return err }},
				{"delete", func() error {
					if !creds.Delete("t", "e") {
						t.Error("credential not deleted")
					}
					return nil
				}},
				{"put-again", func() error { _, err := creds.Put("t", "e", p); return err }},
				{"delete-device", func() error { return devices.Delete("t", "e") }},
			} {
				t.Run(op.name, func(t *testing.T) {
					barrier.Lock()
					started := make(chan struct{})
					done := make(chan error, 1)
					go func() { close(started); done <- op.run() }()
					<-started
					select {
					case err := <-done:
						t.Errorf("mutation bypassed barrier: %v", err)
						barrier.Unlock()
						return
					case <-time.After(100 * time.Millisecond):
					}
					barrier.Unlock()
					select {
					case err := <-done:
						if err != nil {
							t.Fatal(err)
						}
					case <-time.After(3 * time.Second):
						t.Fatal("mutation did not finish")
					}
				})
			}
		})
	}
}
