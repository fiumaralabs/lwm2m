package server

import (
	"errors"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

type failingLegacyReceiptStore struct{ *admissionTestStore }

func (*failingLegacyReceiptStore) RecordUplink(*Registration, Peer, *Message, string, time.Time) (bool, error) {
	return false, errors.New("receipt unavailable")
}

func TestLegacyNotifyReceiptFailureDoesNotApplyEffect(t *testing.T) {
	id := Identity{Mode: ModePSK, PSKIdentity: "test"}
	base := &admissionTestStore{MemoryStore: NewMemoryStore(), allow: true}
	base.Add(&Registration{ID: "r", Endpoint: "e", Identity: id, LastUpdate: time.Now(), Lifetime: time.Hour})
	attempts := 0
	s := New(Config{Store: &failingLegacyReceiptStore{base}, OnNotificationPersist: func(Notification) error { attempts++; return nil }})
	putPSK(t, s, "e", id)
	defer s.Close()
	ob := &Observation{RegistrationID: "r", Composite: true, token: []byte{1}}
	s.obs.add(ob)
	seq := uint32(1)
	cf := lwm2m.FormatSenMLJSON
	msg := &Message{Code: codes.Content, Token: ob.token, Observe: &seq, Format: &cf, Payload: []byte(`[{"n":"/3/0/0","vs":"value"}]`)}
	if err := s.AcceptNotification(admissionTestPeer{id}, msg); err == nil {
		t.Error("expected receipt error")
	}
	if attempts != 0 {
		t.Errorf("effect applied %d times after receipt failure", attempts)
	}
}
