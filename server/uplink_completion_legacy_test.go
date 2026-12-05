package server

import (
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/link"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

type legacyEffectStore struct {
	*admissionTestStore
	receipts int
}

func (s *legacyEffectStore) ProcessUplink(_ *Registration, _ Peer, _ *Message, _ string, _ time.Time, effect func() error) (bool, error) {
	effect()
	s.receipts++ // This legacy implementation persists internally without exposing its outcome.
	return true, nil
}

type legacyWithReceiptStore struct{ *legacyEffectStore }

func (s *legacyWithReceiptStore) RecordUplink(*Registration, Peer, *Message, string, time.Time) (bool, error) {
	return true, nil
}

func TestUplinkCompletionLegacySend(t *testing.T)   { testUplinkCompletionLegacy(t, false) }
func TestUplinkCompletionLegacyNotify(t *testing.T) { testUplinkCompletionLegacy(t, true) }

func testUplinkCompletionLegacy(t *testing.T, notify bool) {
	t.Helper()
	for _, tc := range []struct {
		name, want string
		receipt    bool
	}{{"legacy_only_persists", "unknown", false}, {"both_interfaces_persist", "unknown", true}} {
		t.Run(tc.name, func(t *testing.T) {
			id := Identity{Mode: ModePSK, PSKIdentity: "test"}
			base := &admissionTestStore{MemoryStore: NewMemoryStore(), allow: true}
			base.Add(&Registration{ID: "r", Endpoint: "e", Identity: id, LastUpdate: time.Now(), Lifetime: time.Hour, Objects: []link.Object{{ID: 3}}})
			legacy := &legacyEffectStore{admissionTestStore: base}
			var store Store = legacy
			if tc.receipt {
				store = &legacyWithReceiptStore{legacy}
			}
			s := New(Config{Store: store})
			defer s.Close()
			var events []UplinkCompletion
			s.SetUplinkCompletionHookForTest(func(e UplinkCompletion) { events = append(events, e) })
			defer s.SetUplinkCompletionHookForTest(nil)
			cf := lwm2m.FormatSenMLJSON
			mid := uint16(42)
			m := &Message{Code: codes.POST, Path: "/dp", Token: []byte{9, 8}, MessageID: &mid, Format: &cf, Payload: []byte(`[{"n":"/3/0/0","vs":"value"}]`)}
			if notify {
				ob := &Observation{RegistrationID: "r", Composite: true, token: m.Token}
				s.obs.add(ob)
				seq := uint32(1)
				m.Code, m.Observe = codes.Content, &seq
				if err := s.AcceptNotification(admissionTestPeer{id}, m); err != nil {
					t.Fatal(err)
				}
			} else {
				response, _ := s.HandleUplink(admissionTestPeer{id}, m)
				if response.Code != codes.Changed {
					t.Fatalf("response = %v", response.Code)
				}
			}
			if legacy.receipts != 1 {
				t.Fatalf("persisted receipts = %d, want 1", legacy.receipts)
			}
			if len(events) != 1 {
				t.Fatalf("got %d events, want exactly one", len(events))
			}
			if events[0].Outcome != tc.want {
				t.Fatalf("outcome = %q, want %q", events[0].Outcome, tc.want)
			}
		})
	}
}
