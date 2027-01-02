package coapwire_test

import (
	"context"
	"encoding/hex"
	"errors"
	"testing"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/internal/coapwire"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/transport/lorawan"
	"github.com/fiumaralabs/lwm2m/transport/nidd"
	"github.com/fiumaralabs/lwm2m/transport/sms"
	"github.com/plgd-dev/go-coap/v3/message"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

// Values that cannot be stored are not acknowledged over SMS, NIDD and
// LoRaWAN: a Send gets 5.03 and a confirmable notification gets no ACK, so the
// device sends it again (#1055).
func TestUplinkThatIsNotStoredIsNotAcknowledged(t *testing.T) {
	ctx := context.Background()
	for name, bind := range map[string]func(*testing.T, *server.Server, chan []byte) func([]byte) error{
		"SMS": func(_ *testing.T, srv *server.Server, out chan []byte) func([]byte) error {
			b := sms.New(sms.Config{Server: srv, SMSC: smsc(out), Debug: true})
			return func(p []byte) error { return b.Deliver(ctx, sms.SMS{MSISDN: "12345678", Data: p}) }
		},
		"NIDD": func(_ *testing.T, srv *server.Server, out chan []byte) func([]byte) error {
			b := nidd.New(nidd.Config{Server: srv, SCEF: scef(out)})
			return func(p []byte) error { return b.Deliver(ctx, "12345678", p) }
		},
		"LoRaWAN": func(t *testing.T, srv *server.Server, out chan []byte) func([]byte) error {
			b, err := lorawan.New(lorawan.Config{Server: srv, NS: ns(out), FPort: 10})
			if err != nil {
				t.Fatal(err)
			}
			return func(p []byte) error { return b.Uplink(ctx, "70B3D57ED0001234", 10, p) }
		},
	} {
		t.Run(name, func(t *testing.T) {
			down := false
			persist := func() error {
				if down {
					return errors.New("store down")
				}
				return nil
			}
			srv := server.New(server.Config{
				OnSendPersist:         func(server.SendReceived) error { return persist() },
				OnNotificationPersist: func(server.Notification) error { return persist() },
			})
			defer srv.Close()
			out := make(chan []byte, 4)
			deliver := bind(t, srv, out)
			// exchange returns the reply, or nil if there is none.
			exchange := func(mid uint16, m server.Message) *coapwire.Frame {
				t.Helper()
				b, err := coapwire.Marshal(coapwire.Frame{Type: message.Confirmable, MID: mid, Msg: m})
				if err != nil {
					t.Fatal(err)
				}
				if err := deliver(b); err != nil && !down {
					t.Fatal(err)
				}
				if len(out) == 0 {
					return nil
				}
				f, err := coapwire.Unmarshal(<-out)
				if err != nil {
					t.Fatal(err)
				}
				return &f
			}
			lf, cf, text := lwm2m.FormatLinkFormat, lwm2m.FormatSenMLJSON, lwm2m.FormatText
			if f := exchange(1, server.Message{Code: codes.POST, Path: "/rd", Token: []byte{1}, Format: &lf,
				Query: []string{"ep=dev", "lt=300", "lwm2m=1.1"}, Payload: []byte("</3/0>")}); f == nil || f.Msg.Code != codes.Created {
				t.Fatalf("register: %+v", f)
			}
			// Observe from a peer that answers by itself; the notification
			// then comes in over the binding under test.
			r, after := srv.HandleUplink(&observedPeer{server.Identity{Mode: server.ModeNoSec, Addr: "test:device"}}, &server.Message{Code: codes.POST, Path: "/rd",
				Query: []string{"ep=observed", "lt=300", "lwm2m=1.1"}, Format: &lf, Payload: []byte("</3/0>")})
			after()
			if r.Code != codes.Created {
				t.Fatal(r.Code)
			}
			ob, _, err := srv.Observe(ctx, "observed", lwm2m.MustParsePath("/3/0/9"), server.ObserveOptions{})
			if err != nil {
				t.Fatal(err)
			}
			tok, err := hex.DecodeString(ob.ID)
			if err != nil {
				t.Fatal(err)
			}
			seq := uint32(5)
			send := server.Message{Code: codes.POST, Path: "/dp", Token: []byte{2}, Format: &cf, Payload: []byte(`[{"n":"/3/0/9","v":80}]`)}
			notify := server.Message{Code: codes.Content, Token: tok, Observe: &seq, Format: &text, Payload: []byte("80")}

			down = true
			if f := exchange(2, send); f == nil || f.Msg.Code != codes.ServiceUnavailable {
				t.Errorf("Send that was not stored: %+v, want 5.03", f)
			}
			if f := exchange(3, notify); f != nil {
				t.Errorf("notification that was not stored: %+v, want no reply", f)
			}
			down = false
			if f := exchange(4, send); f == nil || f.Msg.Code != codes.Changed {
				t.Errorf("resent Send: %+v, want 2.04", f)
			}
			if f := exchange(3, notify); f == nil || f.Type != message.Acknowledgement {
				t.Errorf("retransmitted notification: %+v, want an ACK", f)
			}
		})
	}
}
