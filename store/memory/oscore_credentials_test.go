package memory_test

import (
	"bytes"
	"crypto/sha256"
	"crypto/sha512"

	"github.com/fiumaralabs/lwm2m/store/memory"
	"github.com/fiumaralabs/lwm2m/store/storetest"
	"testing"

	"github.com/fiumaralabs/lwm2m/security/oscore"
	"github.com/fiumaralabs/lwm2m/store"
)

func TestOSCORECredentials(t *testing.T) {
	storetest.OSCORECredentials(t, &memory.OSCORECredentials{})
}

func TestDeviceDeleteRemovesOSCORECredentials(t *testing.T) {
	d := &memory.Devices{}
	provider, ok := any(d).(interface {
		OSCORECredentials() store.OSCORECredentials
	})
	if !ok {
		t.Fatal("device store does not expose OSCORE credentials")
	}
	creds := provider.OSCORECredentials()
	for _, tenant := range []string{"a", "b"} {
		if _, err := d.Create(tenant, store.Device{Endpoint: "node"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := creds.Put("a", "node", oscore.Params{MasterSecret: []byte{1}, RecipientID: []byte{2}}); err != nil {
		t.Fatal(err)
	}
	if _, err := creds.Put("b", "node", oscore.Params{MasterSecret: []byte{1}, SenderID: []byte{4}, RecipientID: []byte{3}}); err != nil {
		t.Fatal(err)
	}
	if err := d.Delete("a", "node"); err != nil {
		t.Fatal(err)
	}
	if _, ok := creds.Get("a", "node"); ok {
		t.Fatal("deleted device retains OSCORE credentials")
	}
	if _, ok := creds.Get("b", "node"); !ok {
		t.Fatal("other tenant lost credentials")
	}
}

func TestOSCORESenderTupleSafety(t *testing.T) {
	s := &memory.OSCORECredentials{}
	p := oscore.Params{MasterSecret: []byte{1}, MasterSalt: []byte{2}, IDContext: []byte{3}, SenderID: []byte{4}, RecipientID: []byte{5}}
	if _, err := s.Put("a", "one", p); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put("a", "one", p); err != nil {
		t.Fatalf("self update: %v", err)
	}
	q := p
	q.RecipientID = []byte{6}
	if _, err := s.Put("b", "two", q); err == nil {
		t.Fatal("duplicate sender tuple accepted")
	}
	q.SenderID = q.RecipientID
	if _, err := s.Put("b", "two", q); err == nil {
		t.Fatal("equal IDs accepted")
	}
	q.SenderID = []byte{7}
	if _, err := s.Put("b", "two", q); err != nil {
		t.Fatal(err)
	}
	q.SenderID = p.SenderID
	if _, err := s.Put("b", "two", q); err == nil {
		t.Fatal("conflicting update accepted")
	}
	got, _ := s.Get("b", "two")
	if got.Params.SenderID[0] != 7 {
		t.Fatal("conflict changed record")
	}
	s.Delete("a", "one")
	if _, err := s.Put("b", "two", q); err != nil {
		t.Fatalf("tuple not released: %v", err)
	}
}

func TestOSCOREEffectiveSaltSenderLifecycle(t *testing.T) {
	long256 := bytes.Repeat([]byte{9}, 65)
	digest256 := sha256.Sum256(long256)
	long512 := bytes.Repeat([]byte{9}, 129)
	digest384 := sha512.Sum384(long512)
	digest512 := sha512.Sum512(long512)
	for _, tc := range []struct {
		name          string
		first, second []byte
	}{
		{"absent and zero", nil, []byte{0}},
		{"trailing zero", []byte{1}, []byte{1, 0}},
		{"block boundary", make([]byte, 64), make([]byte, 65)},
		{"sha256 oversized salt", long256, digest256[:]},
		{"sha384 oversized salt", long512, digest384[:]},
		{"sha512 oversized salt", long512, digest512[:]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &memory.OSCORECredentials{}
			p := oscore.Params{MasterSecret: []byte{1}, MasterSalt: tc.first, SenderID: []byte{2}, RecipientID: []byte{3}}
			q := p
			q.MasterSalt = tc.second
			q.RecipientID = []byte{4}
			q.SenderID = []byte{5}
			if _, err := s.Put("a", "one", p); err != nil {
				t.Fatal(err)
			}
			if _, err := s.Put("b", "two", q); err != nil {
				t.Fatal(err)
			}
			q.SenderID = p.SenderID
			if _, err := s.Put("b", "two", q); err != store.ErrDuplicateOSCORESender {
				t.Fatalf("conflicting update: %v", err)
			}
			got, _ := s.Get("b", "two")
			if got.Params.SenderID[0] != 5 {
				t.Fatal("failed update changed record")
			}
			s.Delete("a", "one")
			if _, err := s.Put("b", "two", q); err != nil {
				t.Fatalf("reuse after delete: %v", err)
			}
		})
	}
}

func TestOSCOREDistinctSaltSenderAllowed(t *testing.T) {
	s := &memory.OSCORECredentials{}
	p := oscore.Params{MasterSecret: []byte{1}, MasterSalt: []byte{1}, SenderID: []byte{2}, RecipientID: []byte{3}}
	if _, err := s.Put("a", "one", p); err != nil {
		t.Fatal(err)
	}
	p.MasterSalt = []byte{2}
	p.RecipientID = []byte{4}
	if _, err := s.Put("b", "two", p); err != nil {
		t.Fatalf("distinct salts rejected: %v", err)
	}
}
