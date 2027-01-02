package server

import (
	"errors"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/link"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

type completionStore struct {
	*admissionTestStore
	outcome string
}

func (s *completionStore) ProcessUplink(_ *Registration, _ Peer, _ *Message, _ string, _ time.Time, effect func() error) (bool, error) {
	if s.outcome == "error" {
		return false, errors.New("failed")
	}
	if s.outcome != "duplicate" {
		effect()
	}
	return s.outcome != "duplicate", nil
}

func (s *completionStore) ProcessUplinkDetailed(r *Registration, p Peer, m *Message, op string, at time.Time, effect func() error) (bool, error, string) {
	fresh, err := s.ProcessUplink(r, p, m, op, at, effect)
	return fresh, err, s.outcome
}

func TestUplinkCompletionSend(t *testing.T) {
	for _, outcome := range []string{"recorded", "duplicate", "error", "skipped", "default_off", "rejected"} {
		t.Run(outcome, func(t *testing.T) {
			id := Identity{Mode: ModePSK, PSKIdentity: "test"}
			base := &admissionTestStore{MemoryStore: NewMemoryStore(), allow: true}
			base.Add(&Registration{ID: "r", Endpoint: "e", Identity: id, LastUpdate: time.Now(), Lifetime: time.Hour, Objects: []link.Object{{ID: 3}}})
			var store Store = base
			if outcome != "default_off" {
				store = &completionStore{base, outcome}
			}
			s := New(Config{Store: store})
			putPSK(t, s, "e", id)
			defer s.Close()
			var events []UplinkCompletion
			s.SetUplinkCompletionHookForTest(func(e UplinkCompletion) { events = append(events, e) })
			defer s.SetUplinkCompletionHookForTest(nil)
			cf := lwm2m.FormatSenMLJSON
			mid := uint16(42)
			m := &Message{Code: codes.POST, Path: "/dp", Token: []byte{9, 8}, MessageID: &mid, Format: &cf, Payload: []byte(`[{"n":"/3/0/0","vs":"value"}]`)}
			if outcome == "rejected" {
				m.Format = nil
			}
			response, _ := s.HandleUplink(admissionTestPeer{id}, m)
			if len(events) != 1 {
				t.Fatalf("got %d events", len(events))
			}
			e := events[0]
			if e.Outcome != outcome || string(e.Token) != string(m.Token) || e.MessageID == nil || *e.MessageID != mid {
				t.Fatalf("event = %+v, want %s", e, outcome)
			}
			if outcome == "rejected" && e.Reason == "" {
				t.Fatal("missing reason")
			}
			s.SetUplinkCompletionHookForTest(nil)
			withoutHook, _ := s.HandleUplink(admissionTestPeer{id}, m)
			if withoutHook.Code != response.Code || len(events) != 1 {
				t.Fatalf("nil hook changed response or emitted event: %v vs %v, events=%d", withoutHook.Code, response.Code, len(events))
			}
		})
	}
}
