package server

import (
	"github.com/fiumaralabs/lwm2m"
	"github.com/plgd-dev/go-coap/v3/message/codes"
	"testing"
	"time"
)

func TestUplinkCompletionAfterReceiptDecision(t *testing.T) {
	st := &blockingReceiptStore{admissionTestStore: &admissionTestStore{MemoryStore: NewMemoryStore(), allow: true}, entered: make(chan struct{}), release: make(chan struct{})}
	id := Identity{Mode: ModePSK, PSKIdentity: "id"}
	st.Add(&Registration{ID: "r", Endpoint: "e", Identity: id, LastUpdate: time.Now(), Lifetime: time.Hour})
	s := New(Config{Store: st})
	putPSK(t, s, "e", id)
	defer s.Close()
	ob := &Observation{RegistrationID: "r", Composite: true, token: []byte{1}}
	s.obs.add(ob)
	events := make(chan UplinkCompletion, 2)
	s.SetUplinkCompletionHookForTest(func(e UplinkCompletion) { events <- e })
	defer s.SetUplinkCompletionHookForTest(nil)
	seq := uint32(1)
	mid := uint16(55)
	cf := lwm2m.FormatSenMLJSON
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = s.AcceptNotification(admissionTestPeer{id}, &Message{Code: codes.Content, Token: ob.token, MessageID: &mid, Observe: &seq, Format: &cf, Payload: []byte(`[{"n":"/3/0/0","vs":"value"}]`)})
	}()
	<-st.entered
	select {
	case <-events:
		t.Error("completion before receipt decision")
	default:
	}
	close(st.release)
	<-done
	select {
	case e := <-events:
		if e.Outcome != "recorded" {
			t.Fatalf("outcome %s", e.Outcome)
		}
	default:
		t.Fatal("missing completion")
	}
	select {
	case <-events:
		t.Fatal("extra completion")
	default:
	}
}
