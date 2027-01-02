package server

import (
	"bytes"
	"errors"
	"log"
	"strings"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/link"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

// quietEffectStore keeps a failed effect to itself, as the recorder of the
// admission hook does: it accounts for it as a receipt gap.
type quietEffectStore struct{ *admissionTestStore }

func (s *quietEffectStore) ProcessUplink(_ *Registration, _ Peer, _ *Message, _ string, _ time.Time, effect func() error) (bool, error) {
	_ = effect()
	return true, nil
}

func storeFailureServer(t *testing.T, kind string, cfg Config) (*Server, admissionTestPeer) {
	t.Helper()
	id := Identity{Mode: ModePSK, PSKIdentity: "test"}
	base := &admissionTestStore{MemoryStore: NewMemoryStore(), allow: true}
	base.Add(&Registration{ID: "r", Endpoint: "e", Identity: id, LastUpdate: time.Now(), Lifetime: time.Hour, Objects: []link.Object{{ID: 3}}})
	switch kind {
	case "no recorder":
		cfg.Store = base
	case "legacy recorder":
		cfg.Store = &legacyEffectStore{admissionTestStore: base}
	case "quiet recorder":
		cfg.Store = &quietEffectStore{base}
	}
	s := New(cfg)
	putPSK(t, s, "e", id)
	t.Cleanup(func() { s.Close() })
	return s, admissionTestPeer{id}
}

// A device drops the values of a Send that got 2.04, so it must not get one
// before they are stored (#1055).
func TestSendThatIsNotStoredIsRefused(t *testing.T) {
	for _, kind := range []string{"no recorder", "legacy recorder", "quiet recorder"} {
		t.Run(kind, func(t *testing.T) {
			var output bytes.Buffer
			old := log.Writer()
			log.SetOutput(&output)
			defer log.SetOutput(old)
			down, stored, events := true, 0, 0
			s, peer := storeFailureServer(t, kind, Config{
				OnSendPersist: func(SendReceived) error {
					if down {
						return errors.New("store down")
					}
					stored++
					return nil
				},
				OnEvent: func(e Event) {
					if _, ok := e.(SendReceived); ok {
						events++
					}
				},
			})
			cf := lwm2m.FormatSenMLJSON
			send := func(mid uint16) codes.Code {
				r, after := s.HandleUplink(peer, &Message{Code: codes.POST, Path: "/dp", MessageID: &mid, Format: &cf, Payload: []byte(`[{"n":"/3/0/0","vs":"value"}]`)})
				if !down && stored == 0 {
					t.Error("answered before the values were stored")
				}
				after()
				return r.Code
			}
			if code := send(1); code != codes.ServiceUnavailable {
				t.Errorf("Send that was not stored = %v, want 5.03", code)
			}
			if events != 0 {
				t.Errorf("%d events for a refused Send, want 0", events)
			}
			if lines := strings.Count(output.String(), "\n"); lines != 1 {
				t.Errorf("%d log lines, want 1:\n%s", lines, output.String())
			}
			down = false
			if code := send(2); code != codes.Changed || stored != 1 || events != 1 {
				t.Errorf("resent = %v, stored %d times, %d events; want 2.04, 1, 1", code, stored, events)
			}
		})
	}
}

// The binding acknowledges a notification when AcceptNotification succeeds.
func TestNotificationThatIsNotStoredIsAnError(t *testing.T) {
	for _, kind := range []string{"no recorder", "quiet recorder"} {
		t.Run(kind, func(t *testing.T) {
			down := true
			s, peer := storeFailureServer(t, kind, Config{OnNotificationPersist: func(Notification) error {
				if down {
					return errors.New("store down")
				}
				return nil
			}})
			ob := &Observation{RegistrationID: "r", Composite: true, token: []byte{1}}
			s.obs.add(ob)
			seq, cf := uint32(1), lwm2m.FormatSenMLJSON
			m := &Message{Code: codes.Content, Token: ob.token, Observe: &seq, Format: &cf, Payload: []byte(`[{"n":"/3/0/0","vs":"value"}]`)}
			if err := s.AcceptNotification(peer, m); err == nil {
				t.Error("a notification that was not stored was accepted")
			}
			down = false
			if err := s.AcceptNotification(peer, m); err != nil || !ob.haveSeq {
				t.Errorf("retransmission: %v, want it accepted", err)
			}
		})
	}
}
