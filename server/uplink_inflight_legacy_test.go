package server

import (
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/link"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

type timestampLegacyStore struct {
	*admissionTestStore
	received time.Time
}

func (s *timestampLegacyStore) RecordUplink(_ *Registration, _ Peer, _ *Message, _ string, at time.Time) (bool, error) {
	s.received = at
	return true, nil
}
func TestLegacyUplinkUsesInflightTimestamp(t *testing.T) {
	st := &timestampLegacyStore{admissionTestStore: &admissionTestStore{MemoryStore: NewMemoryStore(), allow: true}}
	id := Identity{Mode: ModePSK, PSKIdentity: "id"}
	st.Add(&Registration{ID: "r", Endpoint: "e", Identity: id, LastUpdate: time.Now(), Lifetime: time.Hour, Objects: []link.Object{{ID: 3}}})
	first := time.Now()
	calls := 0
	s := New(Config{Store: st, Now: func() time.Time { calls++; return first.Add(time.Duration(calls) * time.Second) }})
	putPSK(t, s, "e", id)
	defer s.Close()
	cf := lwm2m.FormatSenMLJSON
	m := &Message{Code: codes.POST, Path: "/dp", Format: &cf, Payload: []byte(`[{"n":"/3/0/0","vs":"value"}]`)}
	s.HandleUplink(admissionTestPeer{id}, m)
	if !st.received.Equal(first.Add(time.Second)) {
		t.Fatalf("receipt timestamp %v, want registered timestamp %v", st.received, first.Add(time.Second))
	}
	ob := &Observation{RegistrationID: "r", Composite: true, token: []byte{1}}
	s.obs.add(ob)
	seq := uint32(1)
	m.Code, m.Token, m.Observe = codes.Content, ob.token, &seq
	before := calls
	if err := s.AcceptNotification(admissionTestPeer{id}, m); err != nil {
		t.Fatal(err)
	}
	if !st.received.Equal(first.Add(time.Duration(before+1) * time.Second)) {
		t.Fatalf("notify receipt timestamp %v, want registered timestamp %v", st.received, first.Add(time.Duration(before+1)*time.Second))
	}
}
