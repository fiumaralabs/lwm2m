package server

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/plgd-dev/go-coap/v3/message/codes"
)

type admissionTestStore struct {
	*MemoryStore
	allow bool
}

func (s *admissionTestStore) AdmittedIngress(_ string, _ Identity) bool { return s.allow }

type admissionTestPeer struct{ id Identity }

func (p admissionTestPeer) Exchange(context.Context, *Message) (*Message, error) { return nil, nil }
func (p admissionTestPeer) Identity() Identity                                   { return p.id }
func (p admissionTestPeer) RemoteAddr() net.Addr                                 { return nil }
func (p admissionTestPeer) Binding() string                                      { return "U" }

func TestAdmissionNotificationGate(t *testing.T) {
	for _, tc := range []struct {
		name                       string
		allow, matching, delivered bool
	}{
		{"unadmitted", false, true, false},
		{"wrong peer", true, false, false},
		{"admitted", true, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &admissionTestStore{MemoryStore: NewMemoryStore(), allow: tc.allow}
			id := Identity{Mode: ModePSK, PSKIdentity: "one"}
			now := time.Now()
			store.Add(&Registration{ID: "r", Endpoint: "e", Identity: id, LastUpdate: now, Lifetime: time.Hour})
			events := 0
			s := New(Config{Store: store, OnEvent: func(e Event) {
				if _, ok := e.(Notification); ok {
					events++
				}
			}})
			defer s.Close()
			ob := &Observation{RegistrationID: "r", Composite: true, token: []byte{1}}
			s.obs.add(ob)
			if !tc.matching {
				id.PSKIdentity = "other"
			}
			seq := uint32(1)
			s.handleNotification(admissionTestPeer{id}, &Message{Code: codes.NotFound, Token: ob.token, Observe: &seq})
			_, exists := s.obs.get(ob.token)
			if tc.delivered {
				if events != 1 || exists || !ob.haveSeq {
					t.Fatalf("admitted notification: events=%d observation=%v sequence=%v", events, exists, ob.haveSeq)
				}
			} else if events != 0 || !exists || ob.haveSeq {
				t.Fatalf("rejected notification had effects: events=%d observation=%v sequence=%v", events, exists, ob.haveSeq)
			}
		})
	}
}
