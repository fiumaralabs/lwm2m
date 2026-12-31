package coapwire_test

import (
	"context"
	"encoding/hex"
	"net"
	"testing"

	"github.com/fiumaralabs/lwm2m"
	_ "github.com/fiumaralabs/lwm2m/codec/all"
	"github.com/fiumaralabs/lwm2m/internal/coapwire"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/transport/lorawan"
	"github.com/fiumaralabs/lwm2m/transport/nidd"
	"github.com/fiumaralabs/lwm2m/transport/sms"
	"github.com/plgd-dev/go-coap/v3/message"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

// observedPeer is a device on another transport that answers every request
// with a first value.
type observedPeer struct{ id server.Identity }

func (p *observedPeer) Exchange(_ context.Context, req *server.Message) (*server.Message, error) {
	f, seq := lwm2m.FormatText, uint32(0)
	return &server.Message{Code: codes.Content, Token: req.Token, Observe: &seq, Format: &f, Payload: []byte("1")}, nil
}
func (p *observedPeer) Identity() server.Identity { return p.id }
func (p *observedPeer) RemoteAddr() net.Addr      { return coapwire.Addr{Net: "test", ID: "device"} }
func (p *observedPeer) Binding() string           { return "U" }

// The networks under the bindings; each passes on what the server sends.
type (
	smsc chan []byte
	scef chan []byte
	ns   chan []byte
)

func (c smsc) Submit(_ context.Context, m sms.SMS) error          { c <- m.Data; return nil }
func (c scef) Submit(_ context.Context, _ string, b []byte) error { c <- b; return nil }
func (c ns) Downlink(_ context.Context, _ string, _ uint8, b []byte, _ bool) error {
	c <- b
	return nil
}

// A notification without the security of its observation gets a Reset over
// SMS, NIDD and LoRaWAN, as over UDP (#998). An unprotected one for an OSCORE
// observation is dropped without a Reset, which would let a forged one end
// the observation at the device.
//
// Proves: OBS-02
func TestNotificationNeedsSecurityOfObservation(t *testing.T) {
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
		for _, tc := range []struct {
			name      string
			id        server.Identity
			reply     message.Type
			delivered bool
		}{
			{"DTLS observation", server.Identity{Mode: server.ModePSK, PSKIdentity: "dev"}, message.Reset, false},
			{"OSCORE observation", server.Identity{Mode: server.ModeOSCORE, OSCORESenderID: []byte("c1"), OSCOREEndpoint: "dev"}, message.Acknowledgement, false},
			{"NoSec observation", server.Identity{Mode: server.ModeNoSec, Addr: "test:device"}, message.Acknowledgement, true},
		} {
			t.Run(name+"/"+tc.name, func(t *testing.T) {
				var values int // the server delivers before Deliver returns
				srv := server.New(server.Config{OnEvent: func(e server.Event) {
					if _, ok := e.(server.Notification); ok {
						values++
					}
				}})
				defer srv.Close()
				if tc.id.Mode == server.ModePSK {
					if err := srv.Security().Put(server.SecurityInfo{Endpoint: "dev", PSKIdentity: "dev", PSKKey: []byte("0123456789abcdef")}); err != nil {
						t.Fatal(err)
					}
				}
				lf := lwm2m.FormatLinkFormat
				r, after := srv.HandleUplink(&observedPeer{tc.id}, &server.Message{Code: codes.POST, Path: "/rd",
					Query: []string{"ep=dev", "lt=300", "lwm2m=1.1"}, Format: &lf, Payload: []byte("</3/0>")})
				after()
				if r.Code != codes.Created {
					t.Fatalf("register: %v", r.Code)
				}
				ob, _, err := srv.Observe(ctx, "dev", lwm2m.MustParsePath("/3/0/9"), server.ObserveOptions{})
				if err != nil {
					t.Fatal(err)
				}

				tok, err := hex.DecodeString(ob.ID)
				if err != nil {
					t.Fatal(err)
				}

				out := make(chan []byte, 4)
				deliver := bind(t, srv, out)
				send := func(typ message.Type, mid uint16, code codes.Code) {
					t.Helper()
					m := server.Message{Code: code, Token: tok}
					if code == codes.Content { // an error notification has no Observe
						f, seq := lwm2m.FormatText, uint32(mid)
						m.Observe, m.Format, m.Payload = &seq, &f, []byte("2")
					}
					b, err := coapwire.Marshal(coapwire.Frame{Type: typ, MID: mid, Msg: m})
					if err != nil {
						t.Fatal(err)
					}
					if err := deliver(b); err != nil {
						t.Fatal(err)
					}
					if typ == message.NonConfirmable && tc.reply == message.Acknowledgement {
						if len(out) != 0 {
							t.Fatalf("reply to %v %v: %x, want none", typ, code, <-out)
						}
						return
					}
					if len(out) != 1 {
						t.Fatalf("%d replies to %v %v, want 1", len(out), typ, code)
					}
					f, err := coapwire.Unmarshal(<-out)
					if err != nil || f.Type != tc.reply || f.Msg.Code != codes.Empty || f.MID != mid {
						t.Fatalf("reply to %v %v: %+v %v, want %v", typ, code, f, err, tc.reply)
					}
				}
				send(message.Confirmable, 50, codes.Content)
				send(message.NonConfirmable, 51, codes.Content)
				want := 0
				if tc.delivered {
					want = 2
				} else {
					send(message.Confirmable, 52, codes.NotFound)
					send(message.NonConfirmable, 53, codes.NotFound)
				}
				if values != want {
					t.Errorf("%d notifications delivered, want %d", values, want)
				}
				if !srv.KnownObservation(tok) {
					t.Error("the observation ended")
				}
			})
		}
	}
}
