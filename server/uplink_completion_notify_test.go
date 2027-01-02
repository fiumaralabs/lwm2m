package server

import (
	"github.com/fiumaralabs/lwm2m"
	"github.com/plgd-dev/go-coap/v3/message/codes"
	"testing"
	"time"
)

func TestUplinkCompletionNotification(t *testing.T) {
	for _, outcome := range []string{"recorded", "duplicate", "error", "skipped", "default_off", "rejected"} {
		t.Run(outcome, func(t *testing.T) {
			id := Identity{Mode: ModePSK, PSKIdentity: "test"}
			base := &admissionTestStore{MemoryStore: NewMemoryStore(), allow: true}
			base.Add(&Registration{ID: "r", Endpoint: "e", Identity: id, LastUpdate: time.Now(), Lifetime: time.Hour})
			var store Store = base
			if outcome != "default_off" {
				store = &completionStore{base, outcome}
			}
			s := New(Config{Store: store})
			putPSK(t, s, "e", id)
			defer s.Close()
			ob := &Observation{RegistrationID: "r", Composite: true, token: []byte{4, 5}}
			if outcome != "rejected" {
				s.obs.add(ob)
			}
			var events []UplinkCompletion
			s.SetUplinkCompletionHookForTest(func(e UplinkCompletion) { events = append(events, e) })
			defer s.SetUplinkCompletionHookForTest(nil)
			seq := uint32(1)
			mid := uint16(73)
			cf := lwm2m.FormatSenMLJSON
			m := &Message{Code: codes.Content, Token: ob.token, MessageID: &mid, Observe: &seq, Format: &cf, Payload: []byte(`[{"n":"/3/0/0","vs":"value"}]`)}
			_ = s.AcceptNotification(admissionTestPeer{id}, m)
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
		})
	}
}
