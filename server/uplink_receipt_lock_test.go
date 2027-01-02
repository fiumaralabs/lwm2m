package server

import (
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

type blockingReceiptStore struct {
	*admissionTestStore
	entered, release chan struct{}
}

func (s *blockingReceiptStore) RecordUplink(*Registration, Peer, *Message, string, time.Time) (bool, error) {
	close(s.entered)
	<-s.release
	return true, nil
}

func TestNotificationPersistenceDoesNotBlockObservationIndex(t *testing.T) {
	st := &blockingReceiptStore{admissionTestStore: &admissionTestStore{MemoryStore: NewMemoryStore(), allow: true}, entered: make(chan struct{}), release: make(chan struct{})}
	id := Identity{Mode: ModePSK, PSKIdentity: "id"}
	st.Add(&Registration{ID: "r", Endpoint: "e", Identity: id, LastUpdate: time.Now(), Lifetime: time.Hour})
	s := New(Config{Store: st})
	putPSK(t, s, "e", id)
	defer s.Close()
	ob := &Observation{RegistrationID: "r", Composite: true, token: []byte{1}}
	s.obs.add(ob)
	seq := uint32(1)
	cf := lwm2m.FormatSenMLJSON
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = s.AcceptNotification(admissionTestPeer{id}, &Message{Code: codes.Content, Token: ob.token, Observe: &seq, Format: &cf, Payload: []byte(`[{"n":"/3/0/0","vs":"value"}]`)})
	}()
	select {
	case <-st.entered:
	case <-time.After(time.Second):
		t.Fatal("receipt write not reached")
	}
	checked := make(chan bool, 1)
	go func() { checked <- s.KnownObservation(ob.token) }()
	select {
	case ok := <-checked:
		if !ok {
			t.Error("observation missing")
		}
	case <-time.After(200 * time.Millisecond):
		t.Error("observation index blocked by receipt write")
	}
	close(st.release)
	<-done
}
