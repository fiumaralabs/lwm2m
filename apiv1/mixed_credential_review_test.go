package apiv1_test

import (
	"crypto/sha256"
	"fmt"
	"github.com/fiumaralabs/lwm2m/apiv1"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fiumaralabs/lwm2m/security/oscore"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store"
	"github.com/fiumaralabs/lwm2m/store/memory"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
)

type revocationBackend interface {
	mixedDeviceStore
	DeleteCredentialSet(string, string) (bool, error)
	OwnsSecurity(server.SecurityStore) bool
	OwnsOSCORECredentials(store.OSCORECredentials) bool
}
type pausedRevocation struct {
	revocationBackend
	entered, proceed chan struct{}
}

func (p *pausedRevocation) DeleteCredentialSet(tenant, ep string) (bool, error) {
	close(p.entered)
	<-p.proceed
	return p.revocationBackend.DeleteCredentialSet(tenant, ep)
}

func TestCredentialDeleteInterleavedMixedPut(t *testing.T) {
	for _, kind := range []string{"memory", "sqlite"} {
		t.Run(kind, func(t *testing.T) {
			var d revocationBackend
			var security server.SecurityStore
			var contexts store.OSCORECredentials
			if kind == "memory" {
				m := &memory.Devices{}
				d, security, contexts = m, m.Security(), m.OSCORECredentials()
			} else {
				s, err := sqlite.Open(filepath.Join(t.TempDir(), "db"))
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = s.Close() })
				d, security, contexts = s, s.Security(), sqlite.OSCORECredentials(s)
			}
			if _, err := d.Create("default", store.Device{Endpoint: "pump"}); err != nil {
				t.Fatal(err)
			}
			p := oscore.Params{MasterSecret: []byte("0123456789abcdef"), SenderID: []byte{1}, RecipientID: []byte{2}}
			a := server.SecurityInfo{Endpoint: "pump", PSKIdentity: "a", PSKKey: []byte("0123456789abcdef")}
			if _, err := d.PutCredentialSet("default", "pump", a, p); err != nil {
				t.Fatal(err)
			}
			paused := &pausedRevocation{revocationBackend: d, entered: make(chan struct{}), proceed: make(chan struct{})}
			srv := server.New(server.Config{Security: security})
			defer srv.Close()
			hash := sha256.Sum256([]byte("lwm_test_secret"))
			keys, err := apiv1.LoadKeys(strings.NewReader(fmt.Sprintf("key_test sha256:%x admin\n", hash)))
			if err != nil {
				t.Fatal(err)
			}
			h := apiv1.New(apiv1.Options{Keys: keys, Devices: paused, Server: srv, OSCORECredentials: contexts})
			req := httptest.NewRequest(http.MethodDelete, "/v1/devices/pump/credentials", nil)
			req.Header.Set("Authorization", "Bearer lwm_test_secret")
			w := httptest.NewRecorder()
			done := make(chan struct{})
			go func() { h.ServeHTTP(w, req); close(done) }()
			select {
			case <-paused.entered:
			case <-done:
				t.Fatalf("DELETE bypassed atomic seam: %d", w.Code)
			}
			a.PSKIdentity = "new"
			if _, err := d.PutCredentialSet("default", "pump", a, p); err != nil {
				close(paused.proceed)
				<-done
				t.Fatal(err)
			}
			close(paused.proceed)
			<-done
			if w.Code != http.StatusNoContent {
				t.Fatalf("DELETE: %d %s", w.Code, w.Body)
			}
			if _, ok := security.ByEndpoint("pump"); ok {
				t.Fatal("PSK remains")
			}
			if _, ok := contexts.Get("default", "pump"); ok {
				t.Fatal("OSCORE remains")
			}
		})
	}
}

func TestMixedCredentialAtomicRevoke(t *testing.T) {
	for _, kind := range []string{"memory", "sqlite"} {
		t.Run(kind, func(t *testing.T) {
			var d mixedDeviceStore
			var security server.SecurityStore
			var contexts store.OSCORECredentials
			if kind == "memory" {
				m := &memory.Devices{}
				d, security, contexts = m, m.Security(), m.OSCORECredentials()
			} else {
				s, err := sqlite.Open(filepath.Join(t.TempDir(), "db"))
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = s.Close() })
				d, security, contexts = s, s.Security(), sqlite.OSCORECredentials(s)
			}
			revoker, ok := d.(interface {
				DeleteCredentialSet(string, string) (bool, error)
			})
			if !ok {
				t.Fatal("atomic revocation unavailable")
			}
			if _, err := d.Create("a", store.Device{Endpoint: "pump"}); err != nil {
				t.Fatal(err)
			}
			p := oscore.Params{MasterSecret: []byte("0123456789abcdef"), SenderID: []byte{1}, RecipientID: []byte{2}}
			a := server.SecurityInfo{Endpoint: "pump", PSKIdentity: "a", PSKKey: []byte("0123456789abcdef")}
			for i := 0; i < 100; i++ {
				if _, err := d.PutCredentialSet("a", "pump", a, p); err != nil {
					t.Fatal(err)
				}
				start := make(chan struct{})
				done := make(chan error, 2)
				go func() { <-start; _, err := d.PutCredentialSet("a", "pump", a, p); done <- err }()
				go func() { <-start; _, err := revoker.DeleteCredentialSet("a", "pump"); done <- err }()
				close(start)
				for j := 0; j < 2; j++ {
					if err := <-done; err != nil {
						t.Fatal(err)
					}
				}
				_, sk := security.ByEndpoint("pump")
				_, oc := contexts.Get("a", "pump")
				if sk != oc {
					t.Fatal("mixed credentials partially revoked")
				}
			}
		})
	}
}

func TestMixedCredentialDuplicateTenantFailsClosed(t *testing.T) {
	for _, kind := range []string{"memory", "sqlite"} {
		t.Run(kind, func(t *testing.T) {
			var d mixedDeviceStore
			var security server.SecurityStore
			var contexts store.OSCORECredentials
			if kind == "memory" {
				m := &memory.Devices{}
				d, security, contexts = m, m.Security(), m.OSCORECredentials()
			} else {
				s, err := sqlite.Open(filepath.Join(t.TempDir(), "db"))
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = s.Close() })
				d, security, contexts = s, s.Security(), sqlite.OSCORECredentials(s)
			}
			for _, tenant := range []string{"a", "b"} {
				if _, err := d.Create(tenant, store.Device{Endpoint: "pump"}); err != nil {
					t.Fatal(err)
				}
			}
			p := oscore.Params{MasterSecret: []byte("0123456789abcdef"), SenderID: []byte{1}, RecipientID: []byte{2}}
			a := server.SecurityInfo{Endpoint: "pump", PSKIdentity: "a", PSKKey: []byte("0123456789abcdef")}
			// A global credential may already exist from before a duplicate device was created.
			if err := security.Put(a); err != nil {
				t.Fatal(err)
			}
			b := a
			b.PSKIdentity = "b"
			if _, err := d.PutCredentialSet("b", "pump", b, p); err == nil {
				t.Fatal("ambiguous write succeeded")
			}
			if got, _ := security.ByEndpoint("pump"); got.PSKIdentity != "a" {
				t.Fatalf("PSK replaced: %s", got.PSKIdentity)
			}
			if _, ok := contexts.Get("b", "pump"); ok {
				t.Fatal("OSCORE written on rejected transaction")
			}
		})
	}
}
