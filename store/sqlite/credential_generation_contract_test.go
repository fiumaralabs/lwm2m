package sqlite_test

import (
	"fmt"
	"path/filepath"
	"sync"
	"testing"

	"github.com/fiumaralabs/lwm2m/security/oscore"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store"
	"github.com/fiumaralabs/lwm2m/store/memory"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
)

type generationDevice interface {
	Create(string, store.Device) (store.Device, error)
	Delete(string, string) error
	CredentialSnapshot(string, string) (server.SecurityInfo, [16]byte, bool, error)
}

func TestCredentialGenerationContract(t *testing.T) {
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "credentials.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	mem := &memory.Devices{}
	for _, tc := range []struct {
		name     string
		devices  generationDevice
		security server.SecurityStore
		oscore   store.OSCORECredentials
	}{
		{"memory", mem, mem.Security(), mem.OSCORECredentials()}, {"sqlite", db, db.Security(), sqlite.OSCORECredentials(db)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, sec := tc.devices, tc.security
			if _, err := d.Create("t", store.Device{Endpoint: "e"}); err != nil {
				t.Fatal(err)
			}
			snapshot := func() (server.SecurityInfo, [16]byte, bool) {
				t.Helper()
				s, g, ok, err := d.CredentialSnapshot("t", "e")
				if err != nil {
					t.Fatal(err)
				}
				return s, g, ok
			}
			_, g, _ := snapshot()
			advance := func() {
				t.Helper()
				_, next, _ := snapshot()
				if g == next {
					t.Fatal("generation did not change")
				}
				g = next
			}
			v := server.SecurityInfo{Endpoint: "e", PSKIdentity: "id", PSKKey: []byte("key")}
			if err := sec.Put(v); err != nil {
				t.Fatal(err)
			}
			advance()
			if got, _, ok := snapshot(); !ok || got.PSKIdentity != v.PSKIdentity {
				t.Fatal("incorrect credential")
			}

			if err := sec.Put(v); err != nil {
				t.Fatal(err)
			}
			advance()
			if _, ok, err := sec.Remove("e"); err != nil || !ok {
				t.Fatal("remove", err)
			}
			advance()
			p := oscore.Params{MasterSecret: []byte("secret"), SenderID: []byte{1}, RecipientID: []byte{2}}
			if _, err := tc.oscore.Put("t", "e", p); err != nil {
				t.Fatal(err)
			}
			advance()
			if _, err := tc.oscore.Put("t", "e", p); err != nil {
				t.Fatal(err)
			}
			advance()
			if !tc.oscore.Delete("t", "e") {
				t.Fatal("oscore delete")
			}
			advance()
			if err := d.Delete("t", "e"); err != nil {
				t.Fatal(err)
			}
			if _, _, _, err := d.CredentialSnapshot("t", "e"); err != store.ErrDeviceNotFound {
				t.Fatal("missing device", err)
			}
			if _, err := d.Create("t", store.Device{Endpoint: "e"}); err != nil {
				t.Fatal(err)
			}
			advance()
			if err := sec.Put(v); err != nil {
				t.Fatal(err)
			}
			if _, err := d.Create("other", store.Device{Endpoint: "e"}); err != nil {
				t.Fatal(err)
			}
			if _, _, ok, err := d.CredentialSnapshot("other", "e"); err == nil || ok {
				t.Fatal("ambiguous owner exposed credential")
			}
		})
	}
}

func TestCredentialSnapshotConcurrentReplace(t *testing.T) {
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "credentials.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	mem := &memory.Devices{}
	for _, tc := range []struct {
		name     string
		devices  generationDevice
		security server.SecurityStore
	}{{"memory", mem, mem.Security()}, {"sqlite", db, db.Security()}} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := tc.devices.Create("t", store.Device{Endpoint: "e"}); err != nil {
				t.Fatal(err)
			}
			if err := tc.security.Put(server.SecurityInfo{Endpoint: "e", PSKIdentity: "initial"}); err != nil {
				t.Fatal(err)
			}
			var wg sync.WaitGroup
			wg.Add(1)
			errs := make(chan error, 1)
			_, initial, _, err := tc.devices.CredentialSnapshot("t", "e")
			if err != nil {
				t.Fatal(err)
			}
			written := map[[16]byte]string{initial: "initial"}
			go func() {
				defer wg.Done()
				for i := 0; i < 500; i++ {
					if err := tc.security.Put(server.SecurityInfo{Endpoint: "e", PSKIdentity: fmt.Sprint(i)}); err != nil {
						errs <- err
						return
					}
					v, g, ok, err := tc.devices.CredentialSnapshot("t", "e")
					if err != nil || !ok || v.PSKIdentity != fmt.Sprint(i) {
						errs <- fmt.Errorf("writer snapshot: %v", err)
						return
					}
					written[g] = v.PSKIdentity
				}
			}()
			seen := map[[16]byte]string{}
			for i := 0; i < 1500; i++ {
				v, g, ok, err := tc.devices.CredentialSnapshot("t", "e")
				if err != nil || !ok {
					t.Fatal("snapshot", err)
				}
				if old, exists := seen[g]; exists && old != v.PSKIdentity {
					t.Fatal("torn credential/generation pair")
				}
				seen[g] = v.PSKIdentity
			}
			wg.Wait()
			close(errs)
			for err := range errs {
				t.Fatal(err)
			}
			for generation, identity := range seen {
				if written[generation] != identity {
					t.Fatal("torn credential/generation pair")
				}
			}
		})
	}
}

func TestCredentialGenerationReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	db, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Create("t", store.Device{Endpoint: "e"}); err != nil {
		t.Fatal(err)
	}
	if err = db.Security().Put(server.SecurityInfo{Endpoint: "e", PSKIdentity: "id"}); err != nil {
		t.Fatal(err)
	}
	_, before, _, err := db.CredentialSnapshot("t", "e")
	if err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s, after, ok, err := db.CredentialSnapshot("t", "e")
	if err != nil || !ok || s.PSKIdentity != "id" || before != after {
		t.Fatal("snapshot changed after reopen", err)
	}
}
