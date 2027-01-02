package coapwire_test

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"log"
	"os"
	"testing"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/internal/coapwire"
	"github.com/fiumaralabs/lwm2m/security/oscore"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/transport/coap"
	"github.com/fiumaralabs/lwm2m/transport/lorawan"
	"github.com/fiumaralabs/lwm2m/transport/nidd"
	"github.com/fiumaralabs/lwm2m/transport/sms"
	"github.com/plgd-dev/go-coap/v3/message"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

const masterSecret = "0123456789abcdef"

// openSMS is an SMS channel security that accepts everything.
type openSMS struct{}

func (openSMS) Seal(_ string, b []byte) (sms.SMS, error) { return sms.SMS{Data: b}, nil }
func (openSMS) Open(m sms.SMS) ([]byte, error)           { return m.Data, nil }

// A device with an OSCORE credential must use OSCORE over SMS, NIDD and
// LoRaWAN too: every unprotected message of it is refused, also on a
// registration made before it got the credential. When the credential cannot
// be looked up the answer is 5.03, never "no credential" (#1081).
func TestDeviceWithOSCORECredentialMustUseOSCORE(t *testing.T) {
	ctx := context.Background()
	const dev = "70B3D57ED0001234" // LoRaWAN: the default endpoint name is the DevEUI
	for name, bind := range map[string]func(*testing.T, *server.Server, chan []byte) func([]byte) error{
		"SMS": func(_ *testing.T, srv *server.Server, out chan []byte) func([]byte) error {
			b := sms.New(sms.Config{Server: srv, SMSC: smsc(out), Security: openSMS{}})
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
			return func(p []byte) error { return b.Uplink(ctx, dev, 10, p) }
		},
	} {
		t.Run(name, func(t *testing.T) {
			var logged bytes.Buffer
			log.SetOutput(&logged)
			defer log.SetOutput(os.Stderr)
			values := 0
			srv := server.New(server.Config{OnEvent: func(e server.Event) {
				switch e.(type) {
				case server.Notification, server.SendReceived:
					values++
				}
			}})
			defer srv.Close()
			var credential, down bool
			coap.New(srv).EnableOSCORE().Lookup = func(_ []byte, ep string) (string, oscore.Params, bool, error) {
				if down {
					return "", oscore.Params{}, false, errors.New("lookup failed: " + masterSecret)
				}
				p := oscore.Params{MasterSecret: []byte(masterSecret), SenderID: []byte("srv"), RecipientID: []byte(ep)}
				return ep, p, credential && (ep == dev || ep == "observed"), nil
			}
			out := make(chan []byte, 4)
			deliver := bind(t, srv, out)
			var mid uint16
			exchange := func(m server.Message) (*coapwire.Frame, error) {
				t.Helper()
				mid++
				b, err := coapwire.Marshal(coapwire.Frame{Type: message.Confirmable, MID: mid, Msg: m})
				if err != nil {
					t.Fatal(err)
				}
				err = deliver(b)
				if len(out) == 0 {
					return nil, err
				}
				raw := <-out
				if bytes.Contains(raw, []byte(masterSecret)) {
					t.Errorf("the reply has the key: %q", raw)
				}
				f, uerr := coapwire.Unmarshal(raw)
				if uerr != nil {
					t.Fatal(uerr)
				}
				return &f, err
			}
			want := func(what string, m server.Message, code codes.Code) *coapwire.Frame {
				t.Helper()
				f, err := exchange(m)
				if err != nil || f == nil || f.Msg.Code != code {
					t.Fatalf("%s: %+v %v, want %v", what, f, err, code)
				}
				return f
			}
			lf, cf, text := lwm2m.FormatLinkFormat, lwm2m.FormatSenMLJSON, lwm2m.FormatText
			register := func(ep string) server.Message {
				q := []string{"lt=300", "lwm2m=1.1"}
				if name != "LoRaWAN" || ep != dev {
					q = append(q, "ep="+ep)
				}
				return server.Message{Code: codes.POST, Path: "/rd", Format: &lf, Query: q, Payload: []byte("</3/0>")}
			}
			loc := want("Register without a credential", register(dev), codes.Created).Msg.Location
			if r, after := srv.HandleUplink(&observedPeer{server.Identity{Mode: server.ModeNoSec, Addr: "test:device"}}, &server.Message{Code: codes.POST, Path: "/rd",
				Query: []string{"ep=observed", "lt=300", "lwm2m=1.1"}, Format: &lf, Payload: []byte("</3/0>")}); r.Code != codes.Created {
				t.Fatal(r.Code)
			} else {
				after()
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
			notify := server.Message{Code: codes.Content, Token: tok, Observe: &seq, Format: &text, Payload: []byte("80")}
			requests := []struct {
				what string
				m    server.Message
			}{
				{"Register", register(dev)},
				{"Update", server.Message{Code: codes.POST, Path: "/rd/" + loc[1]}},
				{"Send", server.Message{Code: codes.POST, Path: "/dp", Format: &cf, Payload: []byte(`[{"n":"/3/0/9","v":80}]`)}},
				{"De-register", server.Message{Code: codes.DELETE, Path: "/rd/" + loc[1]}},
			}

			down = true
			for _, r := range requests {
				want(r.what+" while the lookup fails", r.m, codes.ServiceUnavailable)
			}
			if f, err := exchange(notify); f != nil || err == nil {
				t.Errorf("notification while the lookup fails: %+v %v, want no reply", f, err)
			}

			down, credential = false, true
			for _, r := range requests {
				want(r.what+" with a credential", r.m, codes.Unauthorized)
			}
			if f, err := exchange(notify); err != nil || f == nil || f.Type != message.Reset {
				t.Errorf("notification with a credential: %+v %v, want a Reset", f, err)
			}
			if values != 0 {
				t.Errorf("%d values of the device were accepted", values)
			}
			if _, ok := srv.Store().ByID(loc[1]); !ok {
				t.Error("an unprotected request removed the registration")
			}
			want("Register of another device", register("free"), codes.Created)
			if bytes.Contains(logged.Bytes(), []byte(masterSecret)) {
				t.Errorf("the log has the key: %s", logged.Bytes())
			}
		})
	}
}

// A Send belongs to any registration of its sender, so one endpoint without a
// credential does not let the sender send for one with a credential.
func TestSendOfPeerWithTwoRegistrations(t *testing.T) {
	ctx := context.Background()
	srv := server.New(server.Config{})
	defer srv.Close()
	o := coap.New(srv).EnableOSCORE()
	out := make(chan []byte, 4)
	b := nidd.New(nidd.Config{Server: srv, SCEF: scef(out)})
	lf, cf := lwm2m.FormatLinkFormat, lwm2m.FormatSenMLJSON
	exchange := func(mid uint16, m server.Message) codes.Code {
		t.Helper()
		p, err := coapwire.Marshal(coapwire.Frame{Type: message.Confirmable, MID: mid, Msg: m})
		if err != nil {
			t.Fatal(err)
		}
		if err := b.Deliver(ctx, "12345678", p); err != nil {
			t.Fatal(err)
		}
		f, err := coapwire.Unmarshal(<-out)
		if err != nil {
			t.Fatal(err)
		}
		return f.Msg.Code
	}
	for i, ep := range []string{"free", "bound"} {
		if c := exchange(uint16(i), server.Message{Code: codes.POST, Path: "/rd", Format: &lf, Query: []string{"ep=" + ep, "lt=300", "lwm2m=1.1"}, Payload: []byte("</3/0>")}); c != codes.Created {
			t.Fatal(c)
		}
	}
	if err := o.Put("bound", oscore.Params{MasterSecret: []byte(masterSecret), SenderID: []byte("srv"), RecipientID: []byte("c")}); err != nil {
		t.Fatal(err)
	}
	for mid := uint16(10); mid < 40; mid++ { // the memory store lists in random order
		if c := exchange(mid, server.Message{Code: codes.POST, Path: "/dp", Format: &cf, Payload: []byte(`[{"n":"/3/0/9","v":80}]`)}); c != codes.Unauthorized {
			t.Fatalf("Send = %v, want 4.01", c)
		}
	}
}
