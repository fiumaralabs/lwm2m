package storetest

import (
	"bytes"
	"errors"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/security/oscore"
	"github.com/fiumaralabs/lwm2m/store"
)

// OSCORECredentials checks lifecycle, isolation, uniqueness and ownership.
func OSCORECredentials(t *testing.T, s store.OSCORECredentials) {
	t.Helper()
	p := oscore.Params{MasterSecret: []byte{1, 2}, MasterSalt: []byte{3}, SenderID: []byte{4}, RecipientID: []byte{5}, IDContext: []byte{6}}
	before := time.Now().UTC()
	if existed, err := s.Put("a", "one", p); existed || err != nil {
		t.Fatalf("insert: %v %v", existed, err)
	}
	p.MasterSecret[0] = 9
	c, ok := s.Get("a", "one")
	if !ok || !bytes.Equal(c.Params.MasterSecret, []byte{1, 2}) || c.UpdatedAt.Before(before) {
		t.Fatal("insert or input alias")
	}
	c.Params.MasterSecret[0] = 8
	c, _ = s.Get("a", "one")
	if c.Params.MasterSecret[0] != 1 {
		t.Fatal("output alias")
	}
	if _, ok := s.Get("b", "one"); ok {
		t.Fatal("tenant leak")
	}
	if _, err := s.Put("b", "one", p); !errors.Is(err, store.ErrDuplicateOSCORERecipient) {
		t.Fatalf("duplicate: %v", err)
	}
	p.RecipientID = []byte{7}
	if existed, err := s.Put("b", "one", p); existed || err != nil {
		t.Fatalf("second insert: %v %v", existed, err)
	}
	if _, err := s.Put("a", "one", p); !errors.Is(err, store.ErrDuplicateOSCORERecipient) {
		t.Fatalf("duplicate update: %v", err)
	}
	c, _ = s.Get("a", "one")
	if !bytes.Equal(c.Params.RecipientID, []byte{5}) {
		t.Fatal("conflict mutated record")
	}
	all := s.All()
	if len(all) != 2 {
		t.Fatalf("all: %d", len(all))
	}
	for _, r := range all {
		r.Credential.Params.MasterSalt[0] = 0
	}
	c, _ = s.Get("a", "one")
	if c.Params.MasterSalt[0] != 3 {
		t.Fatal("list alias")
	}
	if !s.Delete("a", "one") || s.Delete("a", "one") {
		t.Fatal("delete")
	}
	p.RecipientID = []byte{5}
	p.SenderID = []byte{8}
	if existed, err := s.Put("a", "two", p); existed || err != nil {
		t.Fatalf("reuse: %v %v", existed, err)
	}
	if existed, err := s.Put("a", "two", p); !existed || err != nil {
		t.Fatalf("replace: %v %v", existed, err)
	}
}
