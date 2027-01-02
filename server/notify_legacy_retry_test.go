package server

import (
	"errors"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

type plainNotifyReceiptStore struct {
	*admissionTestStore
	receipts int
}

func (s *plainNotifyReceiptStore) RecordUplink(*Registration, Peer, *Message, string, time.Time) (bool, error) {
	if s.receipts != 0 {
		return false, nil
	}
	s.receipts++
	return true, nil
}

func TestNotifyLegacyRecordersDeduplicate(t *testing.T) {
	for _, kind := range []string{"plain", "legacy"} {
		for _, failFirst := range []bool{false, true} {
			name := kind + "/success"
			if failFirst {
				name = kind + "/failed_effect"
			}
			t.Run(name, func(t *testing.T) {
				id := Identity{Mode: ModePSK, PSKIdentity: "test"}
				base := &admissionTestStore{MemoryStore: NewMemoryStore(), allow: true}
				base.Add(&Registration{ID: "r", Endpoint: "e", Identity: id, LastUpdate: time.Now(), Lifetime: time.Hour})
				plain := &plainNotifyReceiptStore{admissionTestStore: base}
				legacy := &legacyEffectStore{admissionTestStore: base}
				var store Store = plain
				receipts := func() int { return plain.receipts }
				if kind == "legacy" {
					store = legacy
					receipts = func() int { return legacy.receipts }
				}
				attempts, persisted := 0, 0
				s := New(Config{Store: store, OnNotificationPersist: func(Notification) error {
					attempts++
					if failFirst && attempts == 1 {
						return errors.New("injected persistence failure")
					}
					persisted++
					return nil
				}})
				putPSK(t, s, "e", id)
				defer s.Close()
				var outcomes []string
				s.SetUplinkCompletionHookForTest(func(c UplinkCompletion) { outcomes = append(outcomes, c.Outcome) })
				defer s.SetUplinkCompletionHookForTest(nil)
				ob := &Observation{RegistrationID: "r", Composite: true, token: []byte{1}}
				s.obs.add(ob)
				seq, mid := uint32(1), uint16(42)
				cf := lwm2m.FormatSenMLJSON
				m := &Message{Code: codes.Content, Token: ob.token, Observe: &seq, MessageID: &mid, Format: &cf, Payload: []byte(`[{"n":"/3/0/0","vs":"value"}]`)}
				for i := 0; i < 3; i++ {
					// Bypass sequence filtering while retaining the receipt key.
					if i > 0 {
						seq++
					}
					if err := s.AcceptNotification(admissionTestPeer{id}, m); (err != nil) != (failFirst && i == 0) {
						t.Fatalf("attempt %d: unexpected error: %v", i, err)
					}
				}
				wantPersisted := 1
				if failFirst {
					wantPersisted = 0
				}
				if attempts != 1 || persisted != wantPersisted || receipts() != 1 || len(outcomes) != 3 || outcomes[2] != "duplicate" {
					t.Fatalf("attempts=%d persisted=%d receipts=%d outcomes=%v", attempts, persisted, receipts(), outcomes)
				}
			})
		}
	}
}
