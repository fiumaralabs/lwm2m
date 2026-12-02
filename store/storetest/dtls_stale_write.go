package storetest

import (
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store"
)

// DTLSStaleWrite reproduces a handshake completing after credential revocation.
func DTLSStaleWrite(t *testing.T, devices store.Devices, security server.SecurityStore, sessions store.DTLSSessionStore) {
	snapshot := devices.(store.CredentialSnapshots)
	bound := sessions.(store.BoundDTLSSessionStore)
	t.Helper()
	t.Run("unbound-session-is-not-validated", func(t *testing.T) {
		e := store.DTLSSession{ID: []byte("legacy"), Secret: []byte("secret"), Identity: "psk:legacy", Expires: time.Now().Add(time.Hour)}
		if err := sessions.Set(e); err != nil {
			t.Fatal(err)
		}
		if _, ok, err := bound.GetBound(e.ID, time.Now()); err != nil || ok {
			t.Fatalf("unbound session accepted: present=%v err=%v", ok, err)
		}
	})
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
			_, generation, ok, err := snapshot.CredentialSnapshot("tenant", endpoint)
			if err != nil || !ok {
				t.Fatalf("snapshot: present=%v err=%v", ok, err)
			}
			session := store.DTLSSession{ID: []byte(endpoint), Secret: []byte("session"), Identity: "psk:" + endpoint, Expires: time.Now().Add(time.Hour)}
			if wrote, err := bound.SetBound("tenant", endpoint, generation, session); err != nil || !wrote {
				t.Fatalf("current write: wrote=%v err=%v", wrote, err)
			}
			if _, present, err := bound.GetBound(session.ID, time.Now()); err != nil || !present {
				t.Fatalf("current read: present=%v err=%v", present, err)
			}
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
			// Simulate the old handshake's delayed Set after revocation.
			if wrote, err := bound.SetBound("tenant", endpoint, generation, session); err != nil || wrote {
				t.Fatalf("stale write: wrote=%v err=%v", wrote, err)
			}
			if _, ok, err := bound.GetBound(session.ID, time.Now()); err != nil || ok {
				t.Fatalf("stale session was not rejected: present=%v err=%v", ok, err)
			}
		})
	}
	t.Run("validated-read-prunes-ambiguous-generation", func(t *testing.T) {
		ep := "ambiguous"
		if _, err := devices.Create("tenant", store.Device{Endpoint: ep}); err != nil {
			t.Fatal(err)
		}
		if err := security.Put(server.SecurityInfo{Endpoint: ep, PSKIdentity: ep, PSKKey: []byte("key")}); err != nil {
			t.Fatal(err)
		}
		_, gen, ok, err := snapshot.CredentialSnapshot("tenant", ep)
		if err != nil || !ok {
			t.Fatalf("snapshot: %v %v", ok, err)
		}
		e := store.DTLSSession{ID: []byte(ep), Secret: []byte("secret"), Identity: "psk:" + ep, Expires: time.Now().Add(time.Hour)}
		e.Identity = "psk:not-the-device"
		if wrote, err := bound.SetBound("tenant", ep, gen, e); err != nil || wrote {
			t.Fatalf("wrong identity write: %v %v", wrote, err)
		}
		e.Identity = "psk:" + ep
		if wrote, err := bound.SetBound("tenant", ep, gen, e); err != nil || !wrote {
			t.Fatalf("write: %v %v", wrote, err)
		}
		if _, ok, err := bound.GetBound(e.ID, e.Expires); err != nil || ok {
			t.Fatalf("expired read: %v %v", ok, err)
		}
		if wrote, err := bound.SetBound("tenant", ep, gen, e); err != nil || !wrote {
			t.Fatalf("rewrite: %v %v", wrote, err)
		}
		if _, err := devices.Create("other", store.Device{Endpoint: ep}); err != nil {
			t.Fatal(err)
		}
		if _, ok, err := bound.GetBound(e.ID, time.Now()); err != nil || ok {
			t.Fatalf("ambiguous read: %v %v", ok, err)
		}
		if _, ok, err := sessions.Get(e.ID, time.Now()); err != nil || ok {
			t.Fatalf("pruned session returned: %v %v", ok, err)
		}
	})
	t.Run("old-cannot-overwrite-new", func(t *testing.T) {
		ep := "overwrite"
		if _, err := devices.Create("tenant", store.Device{Endpoint: ep}); err != nil {
			t.Fatal(err)
		}
		cred := server.SecurityInfo{Endpoint: ep, PSKIdentity: ep, PSKKey: []byte("old")}
		if err := security.Put(cred); err != nil {
			t.Fatal(err)
		}
		_, old, _, err := snapshot.CredentialSnapshot("tenant", ep)
		if err != nil {
			t.Fatal(err)
		}
		if err := security.Put(cred); err != nil {
			t.Fatal(err)
		}
		_, current, _, err := snapshot.CredentialSnapshot("tenant", ep)
		if err != nil {
			t.Fatal(err)
		}
		e := store.DTLSSession{ID: []byte(ep), Secret: []byte("new"), Identity: "psk:" + ep, Expires: time.Now().Add(time.Hour)}
		if wrote, err := bound.SetBound("tenant", ep, current, e); err != nil || !wrote {
			t.Fatalf("new write: %v %v", wrote, err)
		}
		e.Secret = []byte("old")
		if wrote, err := bound.SetBound("tenant", ep, old, e); err != nil || wrote {
			t.Fatalf("old write: %v %v", wrote, err)
		}
		got, present, err := sessions.Get(e.ID, time.Now())
		if err != nil || !present || string(got.Secret) != "new" {
			t.Fatalf("new session overwritten: present=%v err=%v", present, err)
		}
	})
}
