package storetest

import (
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store"
)

// DTLSStaleWrite reproduces a handshake completing after credential revocation.
func DTLSStaleWrite(t *testing.T, devices store.Devices, security server.SecurityStore, sessions store.DTLSSessionStore) {
	t.Helper()
	for _, action := range []string{"replace", "replace-same", "revoke", "delete", "delete-recreate"} {
		t.Run(action, func(t *testing.T) {
			endpoint := "stale-" + action
			if _, err := devices.Create("tenant", store.Device{Endpoint: endpoint}); err != nil {
				t.Fatal(err)
			}
			credential := server.SecurityInfo{Endpoint: endpoint, PSKIdentity: endpoint, PSKKey: []byte("old")}
			if err := security.Put(credential); err != nil {
				t.Fatal(err)
			}
			session := store.DTLSSession{ID: []byte(endpoint), Secret: []byte("session"), Identity: "psk:" + endpoint, Expires: time.Now().Add(time.Hour)}
			switch action {
			case "replace", "replace-same":
				if action == "replace" {
					credential.PSKKey = []byte("new")
				}
				if err := security.Put(credential); err != nil {
					t.Fatal(err)
				}
			case "revoke":
				if _, ok, err := security.Remove(endpoint); err != nil || !ok {
					t.Fatalf("remove: ok=%v err=%v", ok, err)
				}
			case "delete", "delete-recreate":
				if err := devices.Delete("tenant", endpoint); err != nil {
					t.Fatal(err)
				}
				if action == "delete-recreate" {
					if _, err := devices.Create("tenant", store.Device{Endpoint: endpoint}); err != nil {
						t.Fatal(err)
					}
					if err := security.Put(credential); err != nil {
						t.Fatal(err)
					}
				}
			}
			// A delayed old handshake must not overwrite a newer valid session.
			if action == "replace" || action == "replace-same" || action == "delete-recreate" {
				t.Run("preserve-current", func(t *testing.T) {
					old := session
					old.ID = []byte(endpoint + "-current")
					current := old
					current.Secret = []byte("new session")
					if err := sessions.Set(current); err != nil {
						t.Fatal(err)
					}
					_ = sessions.Set(old)
					got, ok, err := sessions.Get(old.ID, time.Now())
					if err != nil || !ok || string(got.Secret) != "new session" {
						t.Fatalf("stale write overwrote current session: present=%v err=%v", ok, err)
					}
				})
			}
			// Simulate the old handshake's delayed Set after revocation.
			_ = sessions.Set(session)
			if _, ok, err := sessions.Get(session.ID, time.Now()); err != nil || ok {
				t.Fatalf("stale session was not rejected: present=%v err=%v", ok, err)
			}
		})
	}
}
