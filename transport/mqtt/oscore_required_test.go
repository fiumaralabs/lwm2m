package mqtt

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/bootstrap"
	"github.com/fiumaralabs/lwm2m/security/oscore"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/transport/coap"
)

var oscoreParams = oscore.Params{MasterSecret: []byte("0123456789abcdef"), SenderID: []byte("srv"), RecipientID: []byte("c1")}

// MQTT cannot carry OSCORE, so a device with an OSCORE credential is refused
// on it: 403 for Register and 400 for the rest, as T Tbl 8.5-2 and 8.5-4 have
// no 401. That holds with a trusted broker too, and for a registration made
// before the device got the credential. A failed lookup gives 503 (#1081).
func TestDeviceWithOSCORECredentialIsRefused(t *testing.T) {
	for _, trust := range []bool{false, true} {
		t.Run(fmt.Sprintf("TrustBrokerACL=%v", trust), func(t *testing.T) {
			e := newEnv(t, "", func(c *Config) { c.TrustBrokerACL = trust })
			var credential, down atomic.Bool
			coap.New(e.srv).EnableOSCORE().Lookup = func(_ []byte, name string) (string, oscore.Params, bool, error) {
				if down.Load() {
					return "", oscore.Params{}, false, errors.New("store down")
				}
				return name, oscoreParams, credential.Load() && name == ep, nil
			}
			c := newClient(t, e.addr, e.b.Topic(ep))
			c.register(t)
			requests := []struct {
				op   uint64
				want uint64
			}{{OpRegister, 403}, {OpUpdate, 400}, {OpSend, 400}, {OpDeregister, 400}}
			call := func(op uint64) uint64 {
				t.Helper()
				m := &Message{Operation: u64(op)}
				switch op {
				case OpRegister:
					m.Lifetime, m.Version, m.B, m.Payload = u64(3600), str("1.2"), str("M"), []byte("</3/0>")
				case OpSend:
					m.CT, m.Payload = u64(110), []byte(`[{"n":"/3/0/9","v":80}]`)
				}
				r := c.call(m)
				if len(r.Payload) != 0 {
					t.Errorf("operation %d: answer has a payload: %q", op, r.Payload)
				}
				return *r.Result
			}
			down.Store(true)
			for _, r := range requests {
				if got := call(r.op); got != 503 {
					t.Errorf("operation %d while the lookup fails = %d, want 503", r.op, got)
				}
			}
			down.Store(false)
			credential.Store(true)
			for _, r := range requests {
				if got := call(r.op); got != r.want {
					t.Errorf("operation %d with a credential = %d, want %d", r.op, got, r.want)
				}
			}
			if _, ok := e.srv.Store().ByEndpoint(ep); !ok {
				t.Error("an unprotected request removed the registration")
			}
			newClient(t, e.addr, e.b.Topic("another-device")).register(t)
		})
	}
}

// A Notify of a device that has got an OSCORE credential is dropped, and so is
// one while the credential cannot be looked up.
func TestNotifyOfDeviceWithOSCORECredentialIsDropped(t *testing.T) {
	e := newEnv(t, "")
	o := coap.New(e.srv).EnableOSCORE()
	var down atomic.Bool
	o.Lookup = func([]byte, string) (string, oscore.Params, bool, error) {
		if down.Load() {
			return "", oscore.Params{}, false, errors.New("store down")
		}
		return "", oscore.Params{}, false, nil
	}
	c := newClient(t, e.addr, e.b.Topic(ep))
	c.register(t)
	go func() {
		r := <-c.requests
		c.publish(&Message{Token: r.Token, Result: u64(205), CT: u64(0), Payload: []byte("1")})
	}()
	ob, _, err := e.srv.Observe(t.Context(), ep, lwm2m.MustParsePath("/3/0/9"), server.ObserveOptions{})
	if err != nil {
		t.Fatal(err)
	}
	tok, err := hex.DecodeString(ob.ID)
	if err != nil {
		t.Fatal(err)
	}
	notify := func(v string) {
		c.publish(&Message{Operation: u64(OpNotify), Token: binary.BigEndian.Uint64(tok), CT: u64(0), Payload: []byte(v)})
	}
	notified := func(d time.Duration) bool {
		for end := time.After(d); ; {
			select {
			case ev := <-e.events:
				if _, ok := ev.(server.Notification); ok {
					return true
				}
			case <-end:
				return false
			}
		}
	}
	notify("2")
	if !notified(5 * time.Second) {
		t.Fatal("Notify without a credential was not delivered")
	}
	down.Store(true)
	notify("3")
	if notified(300 * time.Millisecond) {
		t.Error("Notify was delivered while the lookup fails")
	}
	down.Store(false)
	if err := o.Put(ep, oscoreParams); err != nil {
		t.Fatal(err)
	}
	notify("4")
	if notified(300 * time.Millisecond) {
		t.Error("Notify with a credential was delivered")
	}
}

// Bootstrap over MQTT does not serve a device that has an OSCORE context:
// its configuration has keys (#1083). Bootstrap-Request gets 400 and
// Bootstrap-Pack-Request 401 (T Tbl 8.5-1).
func TestBootstrapOfDeviceWithOSCOREContextIsRefused(t *testing.T) {
	const key = "dm-key-0123456789"
	e := newBSEnv(t, "", "", bootstrap.Config{})
	cfg := &bootstrap.BootstrapConfig{
		Security: map[uint16]bootstrap.SecurityConfig{0: {URI: "coaps://dm.example.com", SecurityMode: bootstrap.ModePSK,
			PublicKeyOrID: bootstrap.Bytes("id"), SecretKey: bootstrap.Bytes(key), ServerID: u16p(1)}},
		Servers: map[uint16]bootstrap.ServerConfig{0: {ShortID: 1, Lifetime: 600, Binding: "U"}},
	}
	for _, name := range []string{ep, "another-device"} {
		if err := e.configs.Put(name, cfg); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.bs.EnableOSCORE().Put(ep, oscoreParams); err != nil {
		t.Fatal(err)
	}
	d := newBSDevice(t, e.addr, e.b.Topic(ep), newBootstrapClient(""))
	for op, want := range map[uint64]uint64{OpBootstrapRequest: 400, OpBootstrapPack: 401} {
		r := d.call(&Message{Operation: u64(op)})
		if *r.Result != want || len(r.Payload) != 0 {
			t.Errorf("operation %d = %d with %d bytes, want %d and no payload", op, *r.Result, len(r.Payload), want)
		}
	}
	select {
	case m := <-d.seen:
		t.Errorf("a session ran: operation %d", *m.Operation)
	case <-time.After(300 * time.Millisecond):
	}
	other := newBSDevice(t, e.addr, e.b.Topic("another-device"), newBootstrapClient(""))
	if r := other.call(&Message{Operation: u64(OpBootstrapPack)}); *r.Result != 205 || !bytes.Contains(r.Payload, []byte(key)) {
		t.Errorf("Pack-Request without a context = %d, want 205", *r.Result)
	}
}
