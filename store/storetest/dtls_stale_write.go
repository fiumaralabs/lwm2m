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
	for _, action := range []string{"replace", "delete"} {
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
			if action == "replace" {
				credential.PSKKey = []byte("new")
				if err := security.Put(credential); err != nil {
					t.Fatal(err)
				}
			} else if err := devices.Delete("tenant", endpoint); err != nil {
				t.Fatal(err)
			}
			// Simulate the old handshake's delayed Set after revocation.
			_ = sessions.Set(session)
			if _, ok, err := sessions.Get(session.ID, time.Now()); err != nil || ok {
				t.Fatalf("stale session was not rejected: present=%v err=%v", ok, err)
			}
		})
	}
}
