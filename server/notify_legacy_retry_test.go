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

func TestNotifyPersistenceFailureRetryLegacyRecorders(t *testing.T) {
	for _, kind := range []string{"plain", "legacy"} {
		t.Run(kind, func(t *testing.T) {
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
			attempts, persisted, deliveries := 0, 0, 0
			s := New(Config{Store: store, OnNotificationPersist: func(Notification) error {
				attempts++
				if attempts == 1 {
					return errors.New("injected persistence failure")
				}
				persisted++
				return nil
			}})
			defer s.Close()
			ob := &Observation{RegistrationID: "r", Composite: true, token: []byte{1}}
			s.obs.add(ob)
			seq, mid := uint32(1), uint16(42)
			cf := lwm2m.FormatSenMLJSON
			m := &Message{Code: codes.Content, Token: ob.token, Observe: &seq, MessageID: &mid, Format: &cf, Payload: []byte(`[{"n":"/3/0/0","vs":"value"}]`)}
			for i := 0; i < 3; i++ {
				deliveries++
				if err := s.AcceptNotification(admissionTestPeer{id}, m); err != nil {
					t.Fatal(err)
				}
				if i == 0 && receipts() != 0 {
					t.Fatalf("failed effect committed %d receipts", receipts())
				}
			}
			if deliveries != 3 || attempts != 2 || persisted != 1 || receipts() != 1 {
				t.Fatalf("deliveries=%d persistence attempts=%d persisted=%d receipts=%d", deliveries, attempts, persisted, receipts())
			}
		})
	}
}
