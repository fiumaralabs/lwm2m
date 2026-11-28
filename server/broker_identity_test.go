package server

import (
	"testing"

	"github.com/plgd-dev/go-coap/v3/message/codes"
)

func TestBrokerIdentity(t *testing.T) {
	a := Identity{Mode: ModeBroker, BrokerPrincipal: "pump"}
	if !a.Secure() || a.Mode.String() != "broker" {
		t.Fatal("broker must be secure")
	}
	for _, tc := range []struct {
		b     Identity
		equal bool
	}{
		{Identity{Mode: ModeBroker, BrokerPrincipal: "pump"}, true},
		{Identity{Mode: ModeBroker, BrokerPrincipal: "other"}, false},
		{Identity{Mode: ModeNoSec, Addr: "pump"}, false},
		{Identity{Mode: ModePSK, PSKIdentity: "pump"}, false},
	} {
		if a.Equal(tc.b) != tc.equal || tc.b.Equal(a) != tc.equal {
			t.Fatalf("comparison: %+v", tc.b)
		}
	}
	s := New(Config{})
	defer s.Close()
	if _, code := s.authenticateEndpoint("pump", a); code != 0 {
		t.Fatalf("bound principal: %v", code)
	}
	if _, code := s.authenticateEndpoint("other", a); code != codes.BadRequest {
		t.Fatalf("mismatch: %v", code)
	}
	if _, code := s.authenticateEndpoint("pump", Identity{Mode: ModeBroker}); code != codes.BadRequest {
		t.Fatalf("empty: %v", code)
	}
}
