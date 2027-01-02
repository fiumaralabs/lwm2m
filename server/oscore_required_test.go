package server

import (
	"context"
	"errors"
	"net"
	"testing"

	"github.com/plgd-dev/go-coap/v3/message/codes"
)

type unprotectedPeer struct{ id Identity }

func (*unprotectedPeer) Exchange(context.Context, *Message) (*Message, error) {
	return nil, errors.New("unexpected request")
}
func (p *unprotectedPeer) Identity() Identity { return p.id }
func (*unprotectedPeer) RemoteAddr() net.Addr { return &net.UDPAddr{} }
func (*unprotectedPeer) Binding() string      { return "U" }

// lookupsDown fails every checked lookup of registrations and credentials.
type lookupsDown struct {
	*MemoryStore
	CheckedStore
}

func (lookupsDown) ByIDChecked(string) (*Registration, bool, error) {
	return nil, false, ErrRegistrationUnavailable
}
func (lookupsDown) AllChecked() ([]*Registration, error) { return nil, ErrRegistrationUnavailable }

type securityDown struct{ *MemorySecurityStore }

func (securityDown) ByEndpointChecked(string) (SecurityInfo, bool, error) {
	return SecurityInfo{}, false, ErrRegistrationUnavailable
}
func (securityDown) ByPSKIdentityChecked(string) (SecurityInfo, bool, error) {
	return SecurityInfo{}, false, ErrRegistrationUnavailable
}

// When a store cannot tell which endpoint a message is for, the message is not
// let through: the core's own lookup could work again a moment later (#1081).
func TestRefuseUnprotectedWhenEndpointIsUnknown(t *testing.T) {
	m := NewMemoryStore()
	s := New(Config{Store: lookupsDown{m, infallibleStore{m}}, Security: securityDown{NewMemorySecurityStore()}})
	defer s.Close()
	psk := &unprotectedPeer{Identity{Mode: ModePSK, PSKIdentity: "id"}}
	messages := map[string]*Message{
		"Register without ep": {Code: codes.POST, Path: "/rd", Query: []string{"lt=300", "lwm2m=1.1"}},
		"Update":              {Code: codes.POST, Path: "/rd/x"},
		"De-register":         {Code: codes.DELETE, Path: "/rd/x"},
		"Send":                {Code: codes.POST, Path: "/dp"},
	}
	for what, m := range messages {
		if got := s.RefuseUnprotected(psk, m); got != 0 {
			t.Errorf("%s on a server without OSCORE: %v, want 0", what, got)
		}
	}
	s.AddOSCORELookup(func(string) (bool, error) { return false, nil })
	for what, m := range messages {
		if got := s.RefuseUnprotected(psk, m); got != codes.ServiceUnavailable {
			t.Errorf("%s: %v, want 5.03", what, got)
		}
	}
}

// With several OSCORE layers on a server, a credential in any of them counts,
// also when the lookup in another fails.
func TestRefuseUnprotectedAsksEveryLookup(t *testing.T) {
	s := New(Config{})
	defer s.Close()
	register := &Message{Code: codes.POST, Path: "/rd", Query: []string{"ep=dev"}}
	peer := &unprotectedPeer{}
	s.AddOSCORELookup(func(string) (bool, error) { return false, ErrRegistrationUnavailable })
	if got := s.RefuseUnprotected(peer, register); got != codes.ServiceUnavailable {
		t.Errorf("failed lookup: %v, want 5.03", got)
	}
	s.AddOSCORELookup(func(ep string) (bool, error) { return ep == "dev", nil })
	if got := s.RefuseUnprotected(peer, register); got != codes.Unauthorized {
		t.Errorf("credential in the second: %v, want 4.01", got)
	}
}
