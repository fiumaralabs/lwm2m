package coapwire_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	paho "github.com/eclipse/paho.mqtt.golang"
	"github.com/fiumaralabs/lwm2m"
	_ "github.com/fiumaralabs/lwm2m/codec/all"
	"github.com/fiumaralabs/lwm2m/internal/coapwire"
	"github.com/fiumaralabs/lwm2m/security/oscore"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/transport/coap"
	lwhttp "github.com/fiumaralabs/lwm2m/transport/http"
	"github.com/fiumaralabs/lwm2m/transport/lorawan"
	"github.com/fiumaralabs/lwm2m/transport/mqtt"
	"github.com/fiumaralabs/lwm2m/transport/nidd"
	"github.com/fiumaralabs/lwm2m/transport/sms"
	mochi "github.com/mochi-mqtt/server/v2"
	"github.com/mochi-mqtt/server/v2/listeners"
	"github.com/mochi-mqtt/server/v2/packets"
	"github.com/plgd-dev/go-coap/v3/message"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

const orderEP = "pump"

// plainDevice sends one message without OSCORE and returns the result code in
// the numbering of MQTT and HTTP (4.01 is 401). It can be called concurrently:
// all messages come from the same device.
type plainDevice func(op string) uint64

func wireDevice(t *testing.T, out chan []byte, deliver func([]byte) error) plainDevice {
	var pending sync.Map // MID -> chan codes.Code
	stop := make(chan struct{})
	t.Cleanup(func() { close(stop) })
	go func() {
		for {
			select {
			case <-stop:
				return
			case raw := <-out:
				if f, err := coapwire.Unmarshal(raw); err == nil {
					if c, ok := pending.Load(f.MID); ok {
						c.(chan codes.Code) <- f.Msg.Code
					}
				}
			}
		}
	}()
	var mid atomic.Uint32
	return func(op string) uint64 {
		lf, cf := lwm2m.FormatLinkFormat, lwm2m.FormatSenMLJSON
		m := server.Message{Code: codes.POST, Path: "/rd", Query: []string{"ep=" + orderEP, "lt=300", "lwm2m=1.1"}, Format: &lf, Payload: []byte("</3/0>")}
		if op == "Send" {
			m = server.Message{Code: codes.POST, Path: "/dp", Format: &cf, Payload: []byte(`[{"n":"/3/0/9","v":80}]`)}
		}
		id := uint16(mid.Add(1))
		b, err := coapwire.Marshal(coapwire.Frame{Type: message.Confirmable, MID: id, Msg: m})
		if err != nil {
			t.Error(err)
			return 0
		}
		answer := make(chan codes.Code, 1)
		pending.Store(id, answer)
		if err := deliver(b); err != nil {
			t.Errorf("%s: %v", op, err)
			return 0
		}
		select {
		case c := <-answer:
			return mqtt.Result(c)
		case <-time.After(10 * time.Second):
			t.Errorf("%s: no answer", op)
			return 0
		}
	}
}

// openBroker lets every client connect, publish and subscribe.
type openBroker struct{ mochi.HookBase }

func (*openBroker) ID() string { return "open" }
func (*openBroker) Provides(b byte) bool {
	return b == mochi.OnConnectAuthenticate || b == mochi.OnACLCheck
}
func (*openBroker) OnConnectAuthenticate(*mochi.Client, packets.Packet) bool { return true }
func (*openBroker) OnACLCheck(*mochi.Client, string, bool) bool              { return true }

func mqttDevice(t *testing.T, srv *server.Server) plainDevice {
	broker := mochi.New(&mochi.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err := broker.AddHook(new(openBroker), nil); err != nil {
		t.Fatal(err)
	}
	l := listeners.NewTCP(listeners.Config{ID: "t", Address: "127.0.0.1:0"})
	if err := broker.AddListener(l); err != nil {
		t.Fatal(err)
	}
	go func() { _ = broker.Serve() }()
	t.Cleanup(func() { _ = broker.Close() })
	b, err := mqtt.New(srv, mqtt.Config{Broker: "mqtt://" + l.Address(), TrustBrokerACL: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.Close)
	dev := paho.NewClient(paho.NewClientOptions().AddBroker("tcp://" + l.Address()).SetClientID("dev"))
	if k := dev.Connect(); !k.WaitTimeout(5*time.Second) || k.Error() != nil {
		t.Fatal("connect: ", k.Error())
	}
	t.Cleanup(func() { dev.Disconnect(50) })
	var pending sync.Map // token -> chan uint64
	if k := dev.Subscribe(b.Topic(orderEP), 1, func(_ paho.Client, pm paho.Message) {
		if m, err := mqtt.Unmarshal(pm.Payload()); err == nil && m.Result != nil {
			if c, ok := pending.Load(m.Token); ok {
				c.(chan uint64) <- *m.Result
			}
		}
	}); !k.WaitTimeout(5*time.Second) || k.Error() != nil {
		t.Fatal("subscribe: ", k.Error())
	}
	var token atomic.Uint64
	return func(op string) uint64 {
		code, lt, ver, ct := uint64(mqtt.OpRegister), uint64(300), "1.1", uint64(lwm2m.FormatSenMLJSON)
		m := &mqtt.Message{Operation: &code, Token: token.Add(1), Lifetime: &lt, Version: &ver, Payload: []byte("</3/0>")}
		if op == "Send" {
			code = mqtt.OpSend
			m = &mqtt.Message{Operation: &code, Token: m.Token, CT: &ct, Payload: []byte(`[{"n":"/3/0/9","v":80}]`)}
		}
		raw, err := mqtt.Marshal(m)
		if err != nil {
			t.Error(err)
			return 0
		}
		answer := make(chan uint64, 1)
		pending.Store(m.Token, answer)
		dev.Publish(b.Topic(orderEP), 1, false, raw)
		select {
		case r := <-answer:
			return r
		case <-time.After(10 * time.Second):
			t.Errorf("%s: no answer", op)
			return 0
		}
	}
}

// orderStore stops the next Register when it is about to be stored, and can
// let it go on right after the registrations were listed for a Send.
type orderStore struct {
	server.Store
	pause, split            atomic.Bool
	entered, resume, stored chan struct{}
}

func (s *orderStore) AddChecked(r *server.Registration) (*server.Registration, error) {
	if !s.pause.CompareAndSwap(true, false) {
		return s.Add(r), nil
	}
	close(s.entered)
	<-s.resume
	defer close(s.stored)
	return s.Add(r), nil
}

func (s *orderStore) All() []*server.Registration {
	l := s.Store.All()
	if s.split.CompareAndSwap(true, false) {
		close(s.resume)
		<-s.stored
	}
	return l
}

// A credential that is added while a plain message is on its way through the
// server counts for that message too, on every binding without OSCORE: the
// check is not only made before the core handles the message (#1081).
func TestCredentialAddedWhilePlainMessageIsHandled(t *testing.T) {
	ctx := context.Background()
	for _, b := range []struct {
		name           string
		register, send uint64 // the refusals
		dial           func(*testing.T, *server.Server) plainDevice
	}{
		{"NIDD", 401, 401, func(t *testing.T, srv *server.Server) plainDevice {
			out := make(chan []byte, 16)
			b := nidd.New(nidd.Config{Server: srv, SCEF: scef(out)})
			return wireDevice(t, out, func(p []byte) error { return b.Deliver(ctx, "12345678", p) })
		}},
		{"LoRaWAN", 401, 401, func(t *testing.T, srv *server.Server) plainDevice {
			out := make(chan []byte, 16)
			b, err := lorawan.New(lorawan.Config{Server: srv, NS: ns(out), FPort: 10})
			if err != nil {
				t.Fatal(err)
			}
			return wireDevice(t, out, func(p []byte) error { return b.Uplink(ctx, "70B3D57ED0001234", 10, p) })
		}},
		{"SMS", 401, 401, func(t *testing.T, srv *server.Server) plainDevice {
			out := make(chan []byte, 16)
			b := sms.New(sms.Config{Server: srv, SMSC: smsc(out), Security: openSMS{}})
			return wireDevice(t, out, func(p []byte) error { return b.Deliver(ctx, sms.SMS{MSISDN: "12345678", Data: p}) })
		}},
		{"HTTP", 401, 401, func(_ *testing.T, srv *server.Server) plainDevice {
			b := lwhttp.New(srv, lwhttp.Config{})
			return func(op string) uint64 {
				target, ct, body := "/rd?lt=300&lwm2m=1.1&ep="+orderEP, "application/link-format", "</3/0>"
				if op == "Send" {
					target, ct, body = "/dp", "application/senml+json", `[{"n":"/3/0/9","v":80}]`
				}
				r := httptest.NewRequest("POST", target, strings.NewReader(body))
				r.Header.Set("Content-Type", ct)
				w := httptest.NewRecorder()
				b.ServeHTTP(w, r)
				return uint64(w.Code)
			}
		}},
		{"MQTT", 403, 400, mqttDevice},
	} {
		type env struct {
			srv           *server.Server
			st            *orderStore
			send          plainDevice
			afterLookup   atomic.Bool // add the credential after the next lookup
			values        atomic.Int32
			registrations atomic.Int32
			addCredential func()
		}
		setup := func(t *testing.T) *env {
			e := &env{st: &orderStore{Store: server.NewMemoryStore(), entered: make(chan struct{}), resume: make(chan struct{}), stored: make(chan struct{})}}
			e.srv = server.New(server.Config{Store: e.st, ExpiryCheck: time.Hour, OnEvent: func(ev server.Event) {
				switch ev.(type) {
				case server.SendReceived:
					e.values.Add(1)
				case server.Registered:
					e.registrations.Add(1)
				}
			}})
			t.Cleanup(func() { _ = e.srv.Close() })
			var credential atomic.Bool
			// Like the APIs: store the credential, then end the registration.
			e.addCredential = func() { credential.Store(true); e.srv.RemoveRegistration(orderEP) }
			coap.New(e.srv).EnableOSCORE().Lookup = func(_ []byte, ep string) (string, oscore.Params, bool, error) {
				found := credential.Load()
				if e.afterLookup.CompareAndSwap(true, false) {
					credential.Store(true) // directly in the store, so a registration stays
				}
				return ep, oscore.Params{MasterSecret: []byte(masterSecret), SenderID: []byte("srv"), RecipientID: []byte("dev")}, found, nil
			}
			e.send = b.dial(t, e.srv)
			return e
		}
		want := func(t *testing.T, what string, got, want uint64) {
			t.Helper()
			if got != want {
				t.Errorf("%s = %d, want %d", what, got, want)
			}
		}
		noneLeft := func(t *testing.T, e *env) {
			t.Helper()
			if _, ok := e.srv.Store().ByEndpoint(orderEP); ok {
				t.Error("an unprotected registration is left")
			}
			if n := e.registrations.Load(); n != 0 {
				t.Errorf("%d Registered events", n)
			}
			path := lwm2m.MustParsePath("/3/0/15")
			wctx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
			defer cancel()
			if _, err := e.srv.Write(wctx, orderEP, path, []lwm2m.Node{{Path: path, Value: lwm2m.String("secret")}}, server.WriteOptions{}); !errors.Is(err, server.ErrNotRegistered) {
				t.Errorf("Write = %v, want %v", err, server.ErrNotRegistered)
			}
		}
		// startRegister returns when the Register is about to be stored.
		startRegister := func(t *testing.T, e *env) chan uint64 {
			t.Helper()
			e.st.pause.Store(true)
			result := make(chan uint64, 1)
			go func() { result <- e.send("Register") }()
			select {
			case <-e.st.entered:
			case <-time.After(10 * time.Second):
				t.Fatal("the Register was not stored")
			}
			return result
		}

		t.Run(b.name+"/Register, after the first check", func(t *testing.T) {
			e := setup(t)
			e.afterLookup.Store(true)
			want(t, "Register", e.send("Register"), b.register)
			noneLeft(t, e)
		})
		t.Run(b.name+"/Register, while it is stored", func(t *testing.T) {
			e := setup(t)
			result := startRegister(t, e)
			e.addCredential()
			close(e.st.resume)
			want(t, "Register", <-result, b.register)
			noneLeft(t, e)
		})
		t.Run(b.name+"/Send, after the first check", func(t *testing.T) {
			e := setup(t)
			want(t, "Register without a credential", e.send("Register"), 201)
			e.afterLookup.Store(true)
			want(t, "Send", e.send("Send"), b.send)
			if n := e.values.Load(); n != 0 {
				t.Errorf("%d Sends were delivered", n)
			}
		})
		// The credential is there before the Send starts. Several requests at a
		// time from one device: its Register is stored during the Send.
		t.Run(b.name+"/Send, while a Register is stored", func(t *testing.T) {
			e := setup(t)
			result := startRegister(t, e)
			e.addCredential()
			e.st.split.Store(true)
			got := e.send("Send")
			want(t, "Register", <-result, b.register)
			// 400 is the answer when the Register was already taken back.
			if got != b.send && got != 400 {
				t.Errorf("Send = %d, want a refusal (%d or 400)", got, b.send)
			}
			if n := e.values.Load(); n != 0 {
				t.Errorf("%d Sends were delivered", n)
			}
			noneLeft(t, e)
		})
	}
}
