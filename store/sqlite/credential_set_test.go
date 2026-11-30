package sqlite_test

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/fiumaralabs/lwm2m/security/oscore"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
)

func TestCredentialSetTransaction(t *testing.T) {
	s, err := sqlite.Open(filepath.Join(t.TempDir(), "credentials.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err = s.Create("default", store.Device{Endpoint: "pump"}); err != nil {
		t.Fatal(err)
	}
	p := oscore.Params{MasterSecret: []byte("0123456789abcdef"), SenderID: []byte{1}, RecipientID: []byte{2}}
	sec := server.SecurityInfo{Endpoint: "pump", PSKIdentity: "id", PSKKey: []byte("0123456789abcdef")}
	if existed, err := s.PutCredentialSet("default", "pump", sec, p); err != nil || existed {
		t.Fatalf("put = %v, %v", existed, err)
	}
	if _, ok := s.Security().ByEndpoint("pump"); !ok {
		t.Fatal("missing PSK")
	}
	if _, ok := sqlite.OSCORECredentials(s).Get("default", "pump"); !ok {
		t.Fatal("missing OSCORE")
	}
	if err := s.Security().Put(server.SecurityInfo{Endpoint: "other", PSKIdentity: "duplicate", PSKKey: sec.PSKKey}); err != nil {
		t.Fatal(err)
	}
	sec.PSKIdentity = "duplicate"
	p.RecipientID = []byte{3}
	if _, err := s.PutCredentialSet("default", "pump", sec, p); !errors.Is(err, server.ErrDuplicatePSKIdentity) {
		t.Fatalf("duplicate: %v", err)
	}
	if got, _ := s.Security().ByEndpoint("pump"); got.PSKIdentity != "id" {
		t.Fatalf("PSK changed: %q", got.PSKIdentity)
	}
	if got, _ := sqlite.OSCORECredentials(s).Get("default", "pump"); len(got.Params.RecipientID) != 1 || got.Params.RecipientID[0] != 2 {
		t.Fatal("OSCORE changed")
	}
	if _, err := s.PutCredentialSet("default", "missing", server.SecurityInfo{Endpoint: "missing"}, p); !errors.Is(err, store.ErrDeviceNotFound) {
		t.Fatalf("missing: %v", err)
	}
}
