package server

import (
	"errors"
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

var _ UplinkEffectRecorder = (*legacyEffectStore)(nil)

func (s *legacyEffectStore) ProcessUplink(_ *Registration, _ Peer, _ *Message, _ string, _ time.Time, effect func()) (bool, error) {
	if s.receipts > 0 {
		return false, nil
	}
	effect()
	s.receipts++
	return true, nil
}

type legacyWithReceiptStore struct {
	*legacyEffectStore
	recordCalls int
}

func (s *legacyWithReceiptStore) RecordUplink(*Registration, Peer, *Message, string, time.Time) (bool, error) {
	s.recordCalls++
	return true, nil
}

type awareWithReceiptStore struct {
	*completionStore
	recordCalls int
}

func (s *awareWithReceiptStore) RecordUplink(*Registration, Peer, *Message, string, time.Time) (bool, error) {
	s.recordCalls++
	return true, nil
}

func TestErrorAwareSendRecorderTakesPrecedence(t *testing.T) {
	id := Identity{Mode: ModePSK, PSKIdentity: "test"}
	base := &admissionTestStore{MemoryStore: NewMemoryStore(), allow: true}
	base.Add(&Registration{ID: "r", Endpoint: "e", Identity: id, LastUpdate: time.Now(), Lifetime: time.Hour, Objects: []link.Object{{ID: 3}}})
	store := &awareWithReceiptStore{completionStore: &completionStore{base, "duplicate"}}
	attempts := 0
	s := New(Config{Store: store, OnSendPersist: func(SendReceived) error { attempts++; return nil }})
	putPSK(t, s, "e", id)
	defer s.Close()
	cf := lwm2m.FormatSenMLJSON
	m := &Message{Code: codes.POST, Path: "/dp", Format: &cf, Payload: []byte(`[{"n":"/3/0/0","vs":"value"}]`)}
	response, _ := s.HandleUplink(admissionTestPeer{id}, m)
	if response.Code != codes.Changed || attempts != 0 || store.recordCalls != 0 {
		t.Fatalf("response=%v persistence calls=%d plain recorder calls=%d", response.Code, attempts, store.recordCalls)
	}
}

func TestUplinkCompletionLegacySend(t *testing.T)   { testUplinkCompletionLegacy(t, false) }
func TestUplinkCompletionLegacyNotify(t *testing.T) { testUplinkCompletionLegacy(t, true) }

func TestLegacySendPersistenceFailureRetry(t *testing.T) {
	for _, withReceipt := range []bool{false, true} {
		t.Run(map[bool]string{false: "effect_only", true: "effect_and_receipt"}[withReceipt], func(t *testing.T) {
			id := Identity{Mode: ModePSK, PSKIdentity: "test"}
			base := &admissionTestStore{MemoryStore: NewMemoryStore(), allow: true}
			base.Add(&Registration{ID: "r", Endpoint: "e", Identity: id, LastUpdate: time.Now(), Lifetime: time.Hour, Objects: []link.Object{{ID: 3}}})
			legacy := &legacyEffectStore{admissionTestStore: base}
			both := &legacyWithReceiptStore{legacyEffectStore: legacy}
			var store Store = legacy
			if withReceipt {
				store = both
			}
			attempts, persisted, events := 0, 0, 0
			s := New(Config{Store: store, OnEvent: func(e Event) {
				if _, ok := e.(SendReceived); ok {
					events++
				}
			}, OnSendPersist: func(SendReceived) error {
				attempts++
				if attempts == 1 {
					return errors.New("failed")
				}
				persisted++
				return nil
			}})
			putPSK(t, s, "e", id)
			defer s.Close()
			cf := lwm2m.FormatSenMLJSON
			mid := uint16(42)
			m := &Message{Code: codes.POST, Path: "/dp", Token: []byte{9, 8}, MessageID: &mid, Format: &cf, Payload: []byte(`[{"n":"/3/0/0","vs":"value"}]`)}
			for i := 0; i < 2; i++ {
				want := codes.Changed
				if i == 0 {
					want = codes.ServiceUnavailable
				}
				response, _ := s.HandleUplink(admissionTestPeer{id}, m)
				if response.Code != want {
					t.Fatalf("attempt %d response = %v, want %v", i+1, response.Code, want)
				}
				if i == 0 && legacy.receipts != 0 {
					t.Fatalf("failed effect committed %d receipts", legacy.receipts)
				}
			}
			if attempts != 2 || persisted != 1 || events != 1 || legacy.receipts != 1 || both.recordCalls != 0 {
				t.Fatalf("attempts=%d persisted=%d events=%d receipts=%d fallback=%d", attempts, persisted, events, legacy.receipts, both.recordCalls)
			}
			response, _ := s.HandleUplink(admissionTestPeer{id}, m)
			if response.Code != codes.Changed || attempts != 3 || legacy.receipts != 1 || events != 1 {
				t.Fatalf("duplicate response=%v attempts=%d receipts=%d events=%d", response.Code, attempts, legacy.receipts, events)
			}
		})
	}
}

func TestLegacyEffectFailureIsReported(t *testing.T) {
	legacy := &legacyEffectStore{admissionTestStore: &admissionTestStore{MemoryStore: NewMemoryStore()}}
	s := New(Config{Store: legacy})
	defer s.Close()
	want := errors.New("persistence failed")
	_, err := s.runUplinkEffect(nil, nil, nil, "send", time.Now(), func() error { return want })
	if !errors.Is(err, want) {
		t.Fatalf("error = %v, want %v", err, want)
	}
	// The old callback cannot communicate failure to the recorder; migration
	// to ErrorAwareUplinkEffectRecorder is needed to prevent this receipt.
	if legacy.receipts != 1 {
		t.Fatalf("legacy receipts = %d, want 1", legacy.receipts)
	}
}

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
			both := &legacyWithReceiptStore{legacyEffectStore: legacy}
			var store Store = legacy
			if tc.receipt {
				store = both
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
			if notify {
				seq := uint32(2)
				m.Observe = &seq
				if err := s.AcceptNotification(admissionTestPeer{id}, m); err != nil {
					t.Fatal(err)
				}
			} else {
				response, _ := s.HandleUplink(admissionTestPeer{id}, m)
				if response.Code != codes.Changed {
					t.Fatalf("duplicate response = %v", response.Code)
				}
			}
			if legacy.receipts != 1 || both.recordCalls != 0 {
				t.Fatalf("receipts = %d, fallback calls = %d", legacy.receipts, both.recordCalls)
			}
			if len(events) != 2 || events[1].Outcome != "duplicate" {
				t.Fatalf("duplicate completions = %+v", events)
			}
		})
	}
}
