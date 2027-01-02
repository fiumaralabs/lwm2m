package server

import (
	"context"
	"errors"
	"net"
	"testing"

	"github.com/fiumaralabs/lwm2m"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

// The core itself refuses every message of a peer that is not a CredentialPeer
// when its device has an OSCORE credential. So it does not matter when the
// credential was added after RefuseUnprotected (#1081).
func TestCoreRefusesUnprotectedPeer(t *testing.T) {
	var bound bool
	var lookupErr error
	values := 0
	s := New(Config{OnEvent: func(e Event) {
		switch e.(type) {
		case SendReceived, Notification:
			values++
		}
	}})
	defer s.Close()
	s.AddOSCORELookup(func(string) (bool, error) { return bound, lookupErr })
	peer := &unprotectedPeer{Identity{Mode: ModeNoSec, Addr: "test:device"}}
	lf, text, cf := lwm2m.FormatLinkFormat, lwm2m.FormatText, lwm2m.FormatSenMLJSON
	register := &Message{Code: codes.POST, Path: "/rd", Query: []string{"ep=dev", "lt=300", "lwm2m=1.1"}, Format: &lf, Payload: []byte("</3/0>")}
	r, after := s.HandleUplink(peer, register)
	after()
	if r.Code != codes.Created {
		t.Fatal(r.Code)
	}
	reg, _ := s.Store().ByEndpoint("dev")
	ob := s.newObservation(reg, []lwm2m.Path{lwm2m.MustParsePath("/3/0/9")}, false)
	s.obs.add(ob)
	seq := uint32(5)
	notify := &Message{Code: codes.Content, Token: ob.token, Observe: &seq, Format: &text, Payload: []byte("80")}
	for _, tc := range []struct {
		name  string
		bound bool
		err   error
		want  codes.Code
	}{
		{"lookup fails", false, ErrRegistrationUnavailable, codes.ServiceUnavailable},
		{"credential", true, nil, codes.Unauthorized},
	} {
		bound, lookupErr = tc.bound, tc.err
		for what, m := range map[string]*Message{
			"Register":    register,
			"Update":      {Code: codes.POST, Path: "/rd/" + reg.ID},
			"Send":        {Code: codes.POST, Path: "/dp", Format: &cf, Payload: []byte(`[{"n":"/3/0/9","v":80}]`)},
			"De-register": {Code: codes.DELETE, Path: "/rd/" + reg.ID},
		} {
			r, after := s.HandleUplink(peer, m)
			after()
			if r.Code != tc.want {
				t.Errorf("%s, %s = %v, want %v", tc.name, what, r.Code, tc.want)
			}
		}
		// Only a failed lookup is an error: then the device must send it again.
		if err := s.AcceptNotification(peer, notify); (err != nil) != (tc.err != nil) {
			t.Errorf("%s, Notify: %v", tc.name, err)
		}
	}
	if values != 0 {
		t.Errorf("%d values were accepted", values)
	}
	if got, ok := s.Store().ByEndpoint("dev"); !ok || got.ID != reg.ID {
		t.Error("a refused message changed the registration")
	}
	bound, lookupErr = false, nil
	if err := s.AcceptNotification(peer, notify); err != nil || values != 1 {
		t.Errorf("Notify without a credential: %v, %d values", err, values)
	}
}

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
