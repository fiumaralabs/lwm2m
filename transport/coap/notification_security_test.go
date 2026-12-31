package coap

import (
	"net"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/plgd-dev/go-coap/v3/message"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

// wantReset sends a value and an error notification with tok, CON and NON,
// and expects a Reset for each.
func (p *rawPeer) wantReset(tok message.Token) {
	p.t.Helper()
	for _, typ := range []message.Type{message.Confirmable, message.NonConfirmable} {
		p.mid += 2
		value := notify(typ, tok, p.mid-1, 100, "forged")
		gone := message.Message{Type: typ, Code: codes.NotFound, MessageID: p.mid, Token: tok} // ends an observation
		for _, m := range []message.Message{value, gone} {
			p.send(m)
			if r := p.mustRecv("Reset"); r.Type != message.Reset || r.Code != codes.Empty || r.MessageID != m.MessageID {
				p.t.Fatalf("reply to %v %v: %v, want Reset", m.Type, m.Code, r)
			}
		}
	}
}

// A notification is accepted only with the security of its observation: the
// token is no use on another transport, or in the DTLS session of another
// device (#998).
//
// Proves: OBS-02
func TestNotificationNeedsSecurityOfObservation(t *testing.T) {
	for _, tc := range []struct {
		name           string
		device, sender bool // over DTLS
		requestFirst   bool // the sender has a connection already
	}{
		{"DTLS observation, UDP", true, false, false},
		{"DTLS observation, UDP after a request", true, false, true},
		{"DTLS observation, DTLS of another device", true, true, false},
		{"NoSec observation, DTLS", false, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			d := h.rawPeer(t, "raw", tc.device)
			d.register("raw")
			ob, tok := d.observe(h, "/3/0/0", 1)

			other := h.rawPeer(t, "other", tc.sender)
			if tc.requestFirst {
				other.register("other")
			}
			other.wantReset(tok)
			h.noNotification(t)

			// The observation goes on.
			d.send(notify(message.Confirmable, tok, 9000, 2, "b"))
			notification(t, h, ob)
			if m := d.mustRecv("ACK"); m.Type != message.Acknowledgement || m.MessageID != 9000 {
				t.Fatalf("reply to the device: %v, want ACK", m)
			}
		})
	}
}

// The UDP listener itself refuses the token of a DTLS observation, so that the
// sender takes no connection.
func TestDTLSTokenTakesNoUDPConnection(t *testing.T) {
	h := newHarness(t)
	d := h.rawPeer(t, "raw", true)
	d.register("raw")
	_, tok := d.observe(h, "/3/0/0", 1)
	seen := make(chan net.Addr, 8) // CONs that reached a connection
	h.b.onInboundCON = func(a net.Addr, _ uint16) { seen <- a }
	h.listenOn(t, "127.0.0.1:0")
	h.rawPeer(t, "other", false).wantReset(tok)
	if len(seen) != 0 {
		t.Fatalf("connection for %v", <-seen)
	}
}

// A device that starts a new DTLS session with the same identity keeps its
// observations (C2 in spec/README.md).
func TestNotificationFromNewDTLSSession(t *testing.T) {
	h := newHarness(t)
	d := h.rawPeer(t, "raw", true)
	d.register("raw")
	ob, tok := d.observe(h, "/3/0/0", 1)
	again := h.rawPeer(t, "raw", true)
	again.send(notify(message.Confirmable, tok, 9000, 2, "b"))
	notification(t, h, ob)
	if m := again.mustRecv("ACK"); m.Type != message.Acknowledgement {
		t.Fatalf("reply %v, want ACK", m)
	}
}

// An unprotected notification does not reach an OSCORE observation, over
// plain UDP or DTLS, from a new address or a known one, and cannot end it.
func TestOSCOREObservationNeedsProtectedNotification(t *testing.T) {
	for _, overDTLS := range []bool{false, true} {
		name, cfg := "OSCORE", testclient.Config{Endpoint: "urn:dev:o"}
		if overDTLS {
			name, cfg.PSKIdentity, cfg.PSKKey = "OSCORE over DTLS", "o", []byte("0123456789abcdef")
		}
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			o := h.b.EnableOSCORE()
			if overDTLS {
				if err := h.srv.Security().Put(server.SecurityInfo{Endpoint: cfg.Endpoint, PSKIdentity: cfg.PSKIdentity, PSKKey: cfg.PSKKey}); err != nil {
					t.Fatal(err)
				}
			}
			cp := clientParams("c1")
			if err := o.Put(cfg.Endpoint, cp.Reverse()); err != nil {
				t.Fatal(err)
			}
			c := h.oscoreDevice(cfg, cp)
			r, err := c.Register(h.ctx)
			oscoreCode(t, r, err, "2.01", true)
			ob, _, err := h.srv.Observe(h.ctx, cfg.Endpoint, p("/3/0/9"), server.ObserveOptions{})
			if err != nil {
				t.Fatal(err)
			}
			req, _ := c.LastRequest()

			for _, secure := range []bool{false, true} {
				for _, requestFirst := range []bool{false, true} {
					other := h.rawPeer(t, "other", secure)
					if requestFirst {
						other.register("other")
					}
					for i, typ := range []message.Type{message.Confirmable, message.NonConfirmable} {
						mid := int32(8000 + 2*i)
						other.send(notify(typ, req.Token, mid, 100, "7"))
						other.send(message.Message{Type: typ, Code: codes.NotFound, MessageID: mid + 1, Token: req.Token})
					}
				}
			}
			h.noNotification(t)

			if err := c.Notify(h.ctx, req.Token); err != nil { // protected
				t.Fatal(err)
			}
			notification(t, h, ob)
		})
	}
}

// As TestNotificationNeedsSecurityOfObservation over TCP, which has no
// Reset: the notification is dropped.
func TestTCPNotificationNeedsSecurityOfObservation(t *testing.T) {
	h := newHarness(t)
	addr, err := h.b.ListenTCP("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	d := h.rawPeer(t, "raw", true)
	d.register("raw")
	ob, tok := d.observe(h, "/3/0/0", 1)
	c := testclient.NewTCP(testclient.Config{Endpoint: "other"})
	if err := c.Dial(addr.String(), nil); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	if err := c.Notify(h.ctx, tok, 100); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	h.noNotification(t)
	d.send(notify(message.Confirmable, tok, 9000, 2, "b"))
	notification(t, h, ob)
}
