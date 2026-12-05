package storetest

import (
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store"
)

// DTLSBoundOwner checks that the returned owner belongs to the session, even during rotation.
func DTLSBoundOwner(t *testing.T, devices store.Devices, security server.SecurityStore, sessions store.DTLSSessionStore) {
	t.Helper()
	reader, ok := sessions.(interface {
		GetBoundOwner([]byte, time.Time) (store.DTLSSession, string, string, [16]byte, bool, error)
	})
	if !ok {
		t.Fatal("atomic bound owner read is unavailable")
	}
	bound := sessions.(store.BoundDTLSSessionStore)
	snapshot := devices.(store.CredentialSnapshots)
	legacy := store.DTLSSession{ID: []byte("owner-legacy"), Secret: []byte("secret"), Identity: "psk:legacy", Expires: time.Now().Add(time.Hour)}
	if err := sessions.Set(legacy); err != nil {
		t.Fatal(err)
	}
	if _, _, _, _, present, err := reader.GetBoundOwner(legacy.ID, time.Now()); err != nil || present {
		t.Fatalf("unbound read: %v %v", present, err)
	}
	for _, action := range []string{"rotate", "delete", "move"} {
		t.Run(action, func(t *testing.T) {
			ep := "bound-owner-" + action
			if _, err := devices.Create("owner", store.Device{Endpoint: ep}); err != nil {
				t.Fatal(err)
			}
			credential := server.SecurityInfo{Endpoint: ep, PSKIdentity: ep, PSKKey: []byte("old")}
			if err := security.Put(credential); err != nil {
				t.Fatal(err)
			}
			_, gen, present, err := snapshot.CredentialSnapshot("owner", ep)
			if err != nil || !present {
				t.Fatalf("snapshot: %v %v", present, err)
			}
			session := store.DTLSSession{ID: []byte(ep), Secret: []byte("old-session"), Identity: "psk:" + ep, Expires: time.Now().Add(time.Hour)}
			if ok, err := bound.SetBound("owner", ep, gen, session); err != nil || !ok {
				t.Fatalf("set: %v %v", ok, err)
			}
			check := func(wantPresent bool) {
				got, tenant, endpoint, generation, present, err := reader.GetBoundOwner(session.ID, time.Now())
				if err != nil {
					t.Fatal(err)
				}
				if wantPresent && !present {
					t.Fatal("expected bound session")
				}
				if present && (tenant != "owner" || endpoint != ep || generation != gen || string(got.Secret) != "old-session") {
					t.Fatalf("session paired with wrong owner: %q %q %x", tenant, endpoint, generation)
				}
			}
			check(true)
			if _, _, _, _, present, err := reader.GetBoundOwner(session.ID, session.Expires); err != nil || present {
				t.Fatalf("expired read: %v %v", present, err)
			}
			if ok, err := bound.SetBound("owner", ep, gen, session); err != nil || !ok {
				t.Fatalf("reset: %v %v", ok, err)
			}
			if action == "rotate" {
				done := make(chan error, 1)
				go func() { credential.PSKKey = []byte("new"); done <- security.Put(credential) }()
				for i := 0; i < 100; i++ {
					check(false)
				}
				if err := <-done; err != nil {
					t.Fatal(err)
				}
			} else {
				if err := devices.Delete("owner", ep); err != nil {
					t.Fatal(err)
				}
				if action == "move" {
					if _, err := devices.Create("other", store.Device{Endpoint: ep}); err != nil {
						t.Fatal(err)
					}
					if err := security.Put(credential); err != nil {
						t.Fatal(err)
					}
				}
			}
			_, _, _, _, present, err = reader.GetBoundOwner(session.ID, time.Now())
			if err != nil || present {
				t.Fatalf("stale bound read: %v %v", present, err)
			}
		})
	}
}
