package storetest

import (
	"bytes"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/store"
)

// DTLSSessions exercises the common session persistence contract.
func DTLSSessions(t *testing.T, fresh func() store.DTLSSessionStore) {
	t.Helper()
	s := fresh()
	now := time.Now()
	entry := store.DTLSSession{ID: []byte("id"), Secret: []byte("secret"), Identity: "device", Expires: now.Add(time.Hour)}
	if err := s.Set(entry); err != nil {
		t.Fatal(err)
	}
	entry.Secret[0] = 'X'
	got, ok, err := s.Get([]byte("id"), now)
	if err != nil || !ok || !bytes.Equal(got.Secret, []byte("secret")) || got.Identity != "device" {
		t.Fatalf("get: ok=%v err=%v", ok, err)
	}
	got.Secret[0] = 'X'
	got, ok, err = s.Get([]byte("id"), now)
	if err != nil || !ok || !bytes.Equal(got.Secret, []byte("secret")) {
		t.Fatalf("owned copy: ok=%v err=%v", ok, err)
	}
	if _, ok, err = s.Get([]byte("id"), now.Add(time.Hour)); err != nil || ok {
		t.Fatalf("expiry: ok=%v err=%v", ok, err)
	}
	if _, ok, err = s.Get([]byte("id"), now); err != nil || ok {
		t.Fatalf("expiry not pruned: ok=%v err=%v", ok, err)
	}
	for _, e := range []store.DTLSSession{{ID: []byte("a"), Secret: []byte("x"), Identity: "one", Expires: now.Add(time.Hour)}, {ID: []byte("b"), Secret: []byte("y"), Identity: "two", Expires: now.Add(time.Hour)}} {
		if err := s.Set(e); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.DeleteIdentity("one"); err != nil {
		t.Fatal(err)
	}
	if _, ok, err = s.Get([]byte("a"), now); err != nil || ok {
		t.Fatalf("revocation: ok=%v err=%v", ok, err)
	}
	if _, ok, err = s.Get([]byte("b"), now); err != nil || !ok {
		t.Fatalf("other identity: ok=%v err=%v", ok, err)
	}
	if err := s.Del([]byte("b")); err != nil {
		t.Fatal(err)
	}
	if _, ok, err = s.Get([]byte("b"), now); err != nil || ok {
		t.Fatalf("delete: ok=%v err=%v", ok, err)
	}
	if err := s.Set(store.DTLSSession{}); err == nil {
		t.Fatal("accepted unbound session")
	}
}
