package coap

import (
	"context"
	"net"
	"testing"

	"github.com/fiumaralabs/lwm2m/security/oscore"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/plgd-dev/go-coap/v3/message"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

type cleanupWire struct{ client *oscore.Context }

func (w *cleanupWire) Identity() server.Identity { return server.Identity{} }
func (w *cleanupWire) RemoteAddr() net.Addr      { return &net.UDPAddr{} }
func (w *cleanupWire) Binding() string           { return "S" }
func (w *cleanupWire) Exchange(context.Context, *server.Message) (*server.Message, error) {
	panic("unexpected plaintext exchange")
}
func (w *cleanupWire) ExchangeCoAP(_ context.Context, req message.Message) (message.Message, error) {
	_, x, err := w.client.UnprotectRequest(req)
	if err != nil {
		return message.Message{}, err
	}
	return w.client.ProtectResponse(message.Message{Code: codes.Content, Payload: []byte("ok")}, x, false)
}

func TestOSCOREWirePeersBoundedOnReplacement(t *testing.T) {
	o := &OSCORE{Responder: &oscore.Responder{}}
	w := &cleanupWire{}
	p := clientParams("client").Reverse()
	for i := 0; i < 20; i++ {
		if err := o.Put("device", p); err != nil {
			t.Fatal(err)
		}
		e, _ := o.Get("device")
		o.wirePeer(w, e)
		n := 0
		o.peers.Range(func(_, _ any) bool { n++; return true })
		if n != 1 {
			t.Fatalf("after replacement %d: got %d peers, want 1", i, n)
		}
	}
}

func TestOSCOREWirePeerTrafficAfterReplacement(t *testing.T) {
	o := &OSCORE{Responder: &oscore.Responder{}}
	w := &cleanupWire{}
	for i := 0; i < 2; i++ {
		cp := clientParams("client")
		var err error
		w.client, err = oscore.New(cp)
		if err != nil {
			t.Fatal(err)
		}
		if err := o.Put("device", cp.Reverse()); err != nil {
			t.Fatal(err)
		}
		e, _ := o.Get("device")
		resp, err := o.wirePeer(w, e).Exchange(context.Background(), &server.Message{Code: codes.GET})
		if err != nil || resp.Code != codes.Content || string(resp.Payload) != "ok" {
			t.Fatalf("exchange %d: response=%+v error=%v", i, resp, err)
		}
	}
}

func TestOSCOREWirePeerCleanupIsolation(t *testing.T) {
	o := &OSCORE{Responder: &oscore.Responder{}}
	w := &cleanupWire{}
	p := clientParams("one").Reverse()
	if err := o.Put("one", p); err != nil {
		t.Fatal(err)
	}
	old, _ := o.Get("one")
	o.wirePeer(w, old)
	other := clientParams("two").Reverse()
	if err := o.Put("two", other); err != nil {
		t.Fatal(err)
	}
	second, _ := o.Get("two")
	otherPeer := o.wirePeer(w, second)
	if err := o.Put("one", other); err == nil {
		t.Fatal("duplicate recipient accepted")
	}
	if _, ok := o.peers.Load(oscorePeerKey{w, old}); !ok {
		t.Fatal("failed replacement removed current peer")
	}
	if err := o.Put("one", p); err != nil {
		t.Fatal(err)
	}
	current, _ := o.Get("one")
	o.wirePeer(w, current)
	o.wirePeer(w, old)
	if _, ok := o.peers.Load(oscorePeerKey{w, old}); ok {
		t.Fatal("superseded peer was recached")
	}
	if !o.Remove("one") || o.Remove("one") {
		t.Fatal("unexpected removal result")
	}
	o.wirePeer(w, current)
	if _, ok := o.peers.Load(oscorePeerKey{w, current}); ok {
		t.Fatal("removed peer was recached")
	}
	if o.wirePeer(w, second) != otherPeer {
		t.Fatal("other endpoint peer changed")
	}
}
