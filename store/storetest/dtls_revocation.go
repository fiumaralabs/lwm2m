package storetest

import (
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/security/oscore"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store"
)

// DTLSRevocation checks that credential mutations revoke only their endpoint's sessions.
func DTLSRevocation(t *testing.T, devices store.Devices, security server.SecurityStore, sessions store.DTLSSessionStore) {
	t.Helper()
	now := time.Now()
	for _, kind := range []string{"psk", "x509"} {
		for _, action := range []string{"replace", "remove", "device", "set-replace", "set-remove"} {
			t.Run(kind+"/"+action, func(t *testing.T) {
				ep := kind + "-" + action
				if _, err := devices.Create("a", store.Device{Endpoint: ep}); err != nil {
					t.Fatal(err)
				}
				cred := server.SecurityInfo{Endpoint: ep}
				if kind == "psk" {
					cred.PSKIdentity = "id-" + ep
					cred.PSKKey = []byte("old")
				} else {
					cred.X509 = true
				}
				if err := security.Put(cred); err != nil {
					t.Fatal(err)
				}
				identity := "x509:" + ep
				if kind == "psk" {
					identity = "psk:" + cred.PSKIdentity
				}
				for _, identity := range []string{identity, "other"} {
					e := store.DTLSSession{ID: []byte(ep + identity), Secret: []byte("secret"), Identity: identity, Expires: now.Add(time.Hour)}
					if err := sessions.Set(e); err != nil {
						t.Fatal(err)
					}
				}
				switch action {
				case "set-replace":
					sets := devices.(interface {
						PutCredentialSet(string, string, server.SecurityInfo, oscore.Params) (bool, error)
					})
					_, err := sets.PutCredentialSet("a", ep, cred, oscore.Params{MasterSecret: []byte("0123456789abcdef"), SenderID: []byte("s" + kind), RecipientID: []byte(kind)})
					if err != nil {
						t.Fatal(err)
					}
				case "set-remove":
					sets := devices.(interface {
						DeleteCredentialSet(string, string) (bool, error)
					})
					if _, err := sets.DeleteCredentialSet("a", ep); err != nil {
						t.Fatal(err)
					}
				case "replace":
					if err := security.Put(cred); err != nil {
						t.Fatal(err)
					}
				case "remove":
					if _, ok, err := security.Remove(ep); err != nil || !ok {
						t.Fatalf("remove: %v %v", ok, err)
					}
				case "device":
					if err := devices.Delete("a", ep); err != nil {
						t.Fatal(err)
					}
				}
				if _, ok, err := sessions.Get([]byte(ep+identity), now); err != nil || ok {
					t.Fatalf("session survived: %v %v", ok, err)
				}
				if _, ok, err := sessions.Get([]byte(ep+"other"), now); err != nil || !ok {
					t.Fatalf("other session lost: %v %v", ok, err)
				}
			})
		}
	}
	t.Run("failed-replacement-keeps-session", func(t *testing.T) {
		if err := security.Put(server.SecurityInfo{Endpoint: "existing", PSKIdentity: "taken", PSKKey: []byte("key")}); err != nil {
			t.Fatal(err)
		}
		if err := security.Put(server.SecurityInfo{Endpoint: "source", PSKIdentity: "original", PSKKey: []byte("key")}); err != nil {
			t.Fatal(err)
		}
		if err := sessions.Set(store.DTLSSession{ID: []byte("rollback"), Secret: []byte("secret"), Identity: "psk:original", Expires: now.Add(time.Hour)}); err != nil {
			t.Fatal(err)
		}
		if err := security.Put(server.SecurityInfo{Endpoint: "source", PSKIdentity: "taken", PSKKey: []byte("key")}); err == nil {
			t.Fatal("duplicate credential accepted")
		}
		if _, ok, err := sessions.Get([]byte("rollback"), now); err != nil || !ok {
			t.Fatalf("failed replacement revoked session: %v %v", ok, err)
		}
	})
	t.Run("tenant-and-mode-isolation", func(t *testing.T) {
		if _, err := devices.Create("a", store.Device{Endpoint: "alice"}); err != nil {
			t.Fatal(err)
		}
		if _, err := devices.Create("b", store.Device{Endpoint: "bob"}); err != nil {
			t.Fatal(err)
		}
		if err := security.Put(server.SecurityInfo{Endpoint: "alice", PSKIdentity: "bob", PSKKey: []byte("key")}); err != nil {
			t.Fatal(err)
		}
		if err := security.Put(server.SecurityInfo{Endpoint: "bob", X509: true}); err != nil {
			t.Fatal(err)
		}
		for _, identity := range []string{"psk:bob", "x509:bob"} {
			if err := sessions.Set(store.DTLSSession{ID: []byte(identity), Secret: []byte("secret"), Identity: identity, Expires: now.Add(time.Hour)}); err != nil {
				t.Fatal(err)
			}
		}
		if err := devices.Delete("b", "alice"); err == nil {
			t.Fatal("wrong tenant deleted device")
		}
		if _, ok, err := sessions.Get([]byte("psk:bob"), now); err != nil || !ok {
			t.Fatalf("wrong tenant revoked: %v %v", ok, err)
		}
		if err := devices.Delete("a", "alice"); err != nil {
			t.Fatal(err)
		}
		if _, ok, err := sessions.Get([]byte("psk:bob"), now); err != nil || ok {
			t.Fatalf("PSK not revoked: %v %v", ok, err)
		}
		if _, ok, err := sessions.Get([]byte("x509:bob"), now); err != nil || !ok {
			t.Fatalf("other tenant/mode revoked: %v %v", ok, err)
		}
	})
}
