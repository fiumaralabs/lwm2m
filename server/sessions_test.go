package server_test

import (
	"testing"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

// trackedPeer counts how often it is told that Registered changed.
type trackedPeer struct {
	fakePeer
	changes int
}

func (p *trackedPeer) RegistrationChanged() { p.changes++ }

func registerOn(t *testing.T, s *server.Server, p server.Peer, ep string) (id string, after func()) {
	t.Helper()
	cf := lwm2m.FormatLinkFormat
	r, after := s.HandleUplink(p, &server.Message{Code: codes.POST, Path: "/rd",
		Query: []string{"ep=" + ep, "lt=60", "lwm2m=1.1"}, Format: &cf, Payload: []byte("</3/0>")})
	if r == nil || r.Code != codes.Created {
		t.Fatalf("register %s: %+v", ep, r)
	}
	return r.Location[1], after
}

// Registered holds while any registration uses the session, and the session is
// told when it changes.
func TestRegisteredCountsRegistrations(t *testing.T) {
	h := newHarness(t)
	p := &trackedPeer{}
	one, after := registerOn(t, h.srv, p, "one")
	after()
	_, after = registerOn(t, h.srv, p, "two")
	after()
	if !h.srv.Registered(p) || p.changes != 1 {
		t.Fatalf("registered %v after %d changes, want true after 1", h.srv.Registered(p), p.changes)
	}
	r, after := h.srv.HandleUplink(p, &server.Message{Code: codes.DELETE, Path: "/rd/" + one})
	if after(); r.Code != codes.Deleted {
		t.Fatalf("de-register: %+v", r)
	}
	if !h.srv.Registered(p) {
		t.Error("not registered after one of two registrations ended")
	}
	h.srv.RemoveRegistration("two")
	if h.srv.Registered(p) || p.changes != 2 {
		t.Errorf("registered %v after %d changes, want false after 2", h.srv.Registered(p), p.changes)
	}
}

// The actions after the reply to a Register can run after those of the
// Register that replaced it. The first session is not registered then.
func TestReplacedSessionIsNotRegistered(t *testing.T) {
	h := newHarness(t)
	first, second := &trackedPeer{}, &trackedPeer{}
	_, afterFirst := registerOn(t, h.srv, first, "dev")
	_, afterSecond := registerOn(t, h.srv, second, "dev")
	afterSecond()
	afterFirst()
	if h.srv.Registered(first) || !h.srv.Registered(second) {
		t.Errorf("registered: first %v, second %v; want only the second", h.srv.Registered(first), h.srv.Registered(second))
	}
}

// An Update moves the registration to the session it came on.
func TestUpdateMovesSession(t *testing.T) {
	h := newHarness(t)
	first, second := &trackedPeer{}, &trackedPeer{}
	id, after := registerOn(t, h.srv, first, "dev")
	after()
	r, after := h.srv.HandleUplink(second, &server.Message{Code: codes.POST, Path: "/rd/" + id})
	if after(); r.Code != codes.Changed {
		t.Fatalf("update: %+v", r)
	}
	if h.srv.Registered(first) || !h.srv.Registered(second) {
		t.Errorf("registered: first %v, second %v; want only the second", h.srv.Registered(first), h.srv.Registered(second))
	}
}
