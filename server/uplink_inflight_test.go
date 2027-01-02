package server

import (
	"errors"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/link"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

type inflightBlockingStore struct {
	*admissionTestStore
	entered chan time.Time
	release chan struct{}
	fail    bool
}

func (s *inflightBlockingStore) ProcessUplink(_ *Registration, _ Peer, _ *Message, _ string, at time.Time, effect func() error) (bool, error) {
	s.entered <- at
	<-s.release
	if s.fail {
		return false, errors.New("injected failure")
	}
	return true, effect()
}

func TestUplinkInflightWatermark(t *testing.T) {
	for _, operation := range []string{"send", "notify"} {
		for _, fail := range []bool{false, true} {
			name := operation
			if fail {
				name += "/failure"
			} else {
				name += "/success"
			}
			t.Run(name, func(t *testing.T) {
				id := Identity{Mode: ModePSK, PSKIdentity: "test"}
				st := &inflightBlockingStore{admissionTestStore: &admissionTestStore{MemoryStore: NewMemoryStore(), allow: true}, entered: make(chan time.Time, 1), release: make(chan struct{}), fail: fail}
				st.Add(&Registration{ID: "r", Endpoint: "e", Identity: id, LastUpdate: time.Now(), Lifetime: time.Hour, Objects: []link.Object{{ID: 3}}})
				s := New(Config{Store: st})
				putPSK(t, s, "e", id)
				defer s.Close()
				watermark, ok := any(s).(interface{ LowWatermark() time.Time })
				if !ok {
					t.Fatal("server must expose an in-flight low watermark")
				}
				cf := lwm2m.FormatSenMLJSON
				msg := &Message{Code: codes.POST, Path: "/dp", Format: &cf, Payload: []byte(`[{"n":"/3/0/0","vs":"value"}]`)}
				ob := &Observation{RegistrationID: "r", Composite: true, token: []byte{1}}
				s.obs.add(ob)
				seq := uint32(1)
				if operation == "notify" {
					msg.Code = codes.Content
					msg.Token = ob.token
					msg.Observe = &seq
				}
				done := make(chan struct{})
				go func() {
					defer close(done)
					if operation == "send" {
						s.HandleUplink(admissionTestPeer{id}, msg)
					} else {
						_ = s.AcceptNotification(admissionTestPeer{id}, msg)
					}
				}()
				var accepted time.Time
				select {
				case accepted = <-st.entered:
				case <-time.After(3 * time.Second):
					t.Fatal("recorder not reached")
				}
				if got := watermark.LowWatermark(); got.After(accepted) {
					t.Errorf("in-flight watermark %v exceeds accepted %v", got, accepted)
				}
				close(st.release)
				select {
				case <-done:
				case <-time.After(3 * time.Second):
					t.Fatal("uplink did not finish")
				}
				if got := watermark.LowWatermark(); !got.After(accepted) {
					t.Errorf("watermark %v did not advance beyond %v", got, accepted)
				}
			})
		}
	}
}
