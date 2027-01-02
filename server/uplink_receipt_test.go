package server

import (
	"errors"
	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/link"
	"github.com/plgd-dev/go-coap/v3/message/codes"
	"testing"
	"time"
)

type receiptTestStore struct {
	*admissionTestStore
	calls     int
	fail      bool
	duplicate bool
}

func (s *receiptTestStore) RecordUplink(_ *Registration, _ Peer, _ *Message, _ string, _ time.Time) (bool, error) {
	s.calls++
	if s.fail {
		return false, errors.New("disk unavailable")
	}
	return !s.duplicate, nil
}
func TestUplinkReceiptsBeforeEffects(t *testing.T) {
	st := &receiptTestStore{admissionTestStore: &admissionTestStore{MemoryStore: NewMemoryStore(), allow: true}}
	id := Identity{Mode: ModePSK, PSKIdentity: "id"}
	peer := admissionTestPeer{id}
	now := time.Now()
	st.Add(&Registration{ID: "r", Endpoint: "e", Identity: id, LastUpdate: now, Lifetime: time.Hour, Objects: []link.Object{{ID: 3}}})
	events := 0
	s := New(Config{Store: st, OnEvent: func(Event) { events++ }})
	putPSK(t, s, "e", id)
	defer s.Close()
	cf := lwm2m.FormatSenMLJSON
	m := &Message{Code: codes.POST, Path: "/dp", Format: &cf, Payload: []byte(`[{"n":"/3/0/0","vs":"value"}]`)}
	st.fail = true
	r, after := s.HandleUplink(peer, m)
	after()
	if r.Code != codes.ServiceUnavailable || events != 0 || st.calls != 1 {
		t.Fatalf("failed persistence: response=%v events=%d calls=%d", r, events, st.calls)
	}
	st.fail = false
	st.duplicate = true
	r, after = s.HandleUplink(peer, m)
	after()
	if r.Code != codes.Changed || events != 0 {
		t.Fatal("duplicate had effects")
	}
	st.duplicate = false
	r, after = s.HandleUplink(peer, m)
	after()
	if r.Code != codes.Changed || events != 1 {
		t.Fatal("accepted Send missing")
	}
	ob := &Observation{RegistrationID: "r", Composite: true, token: []byte{1}}
	s.obs.add(ob)
	seq := uint32(1)
	n := &Message{Code: codes.Content, Token: ob.token, Observe: &seq, Format: &cf, Payload: m.Payload}
	st.fail = true
	if err := s.AcceptNotification(peer, n); err == nil || ob.haveSeq || events != 1 {
		t.Fatal("receipt failure must block Notify")
	}
	st.fail = false
	if err := s.AcceptNotification(peer, n); err != nil || events != 2 {
		t.Fatalf("Notify retry: %v events=%d", err, events)
	}
	calls := st.calls
	s.AcceptNotification(peer, n)
	if st.calls != calls || events != 2 {
		t.Fatal("stale Notify recorded")
	}
	st.duplicate = true
	seq++
	s.AcceptNotification(peer, n)
	if events != 2 || ob.lastSeq != 1 {
		t.Fatal("duplicate Notify had effects")
	}
	calls = st.calls
	st.allow = false
	seq++
	s.AcceptNotification(peer, n)
	if st.calls != calls || events != 2 {
		t.Fatal("unadmitted Notify recorded")
	}
	r, after = s.HandleUplink(peer, m)
	after()
	if r.Code != codes.Forbidden || st.calls != calls {
		t.Fatal("unadmitted Send recorded")
	}
}
