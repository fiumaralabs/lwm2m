package coap

import (
	"crypto"
	"crypto/tls"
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
	before := h.openPeers()
	h.rawPeer(t, "other", false).wantReset(tok)
	if len(seen) != 0 {
		t.Fatalf("connection for %v", <-seen)
	}
	if n := h.openPeers(); n != before {
		t.Errorf("%d peers, want %d", n, before)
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

// An X.509 device is its certificate, not its name: a renewed certificate, or
// another one with the same CN, does not notify for an observation made with
// the first. The same certificate does, in a new session.
//
// Proves: OBS-02
func TestX509NotificationNeedsSameCertificate(t *testing.T) {
	s := newSecure(t)
	cert := s.x509Client("dev")
	dial := func(c tls.Certificate) *rawPeer {
		t.Helper()
		return rawDTLSPeer(t, "dev", s.addr, testclient.X509Config(c, s.pki.pool, "lwm2m.test"))
	}
	d := dial(cert)
	d.register("dev")
	ob, tok := d.observe(s.harness, "/3/0/0", 1)

	for _, other := range []struct {
		name string
		cert tls.Certificate
	}{
		{"renewed, same CN and key", s.pki.issueKey(t, cert.PrivateKey.(crypto.Signer), "dev")},
		{"same CN, other key", s.pki.issue(t, "dev")},
		{"other device", s.x509Client("other")},
	} {
		t.Run(other.name, func(t *testing.T) {
			p := dial(other.cert)
			p.t = t
			p.wantReset(tok)
			s.noNotification(t)
		})
	}

	again := dial(cert)
	again.send(notify(message.Confirmable, tok, 9000, 2, "b"))
	notification(t, s.harness, ob)
	if m := again.mustRecv("ACK"); m.Type != message.Acknowledgement || m.MessageID != 9000 {
		t.Fatalf("reply %v, want ACK", m)
	}
}

// wantNoReset sends a value and an error notification with tok, CON and NON,
// and expects no Reset.
func (p *rawPeer) wantNoReset(tok message.Token) {
	p.t.Helper()
	for i, typ := range []message.Type{message.Confirmable, message.NonConfirmable} {
		mid := int32(8000 + 2*i)
		p.send(notify(typ, tok, mid, 100, "7"))
		p.send(message.Message{Type: typ, Code: codes.NotFound, MessageID: mid + 1, Token: tok})
	}
	for {
		m, ok := p.recv(100 * time.Millisecond)
		if !ok {
			return
		}
		if m.Type == message.Reset {
			p.t.Fatalf("reply to an unprotected notification: %v, want no Reset", m)
		}
	}
}

// An unprotected notification does not reach an OSCORE observation, over
// plain UDP or DTLS, from a new address or a known one, and cannot end it.
// It gets a Reset from a sender on another transport or with another DTLS
// identity than the device. Otherwise it may be forged in the name of the
// device, and a Reset would end the observation there: it is dropped.
//
// Proves: OBS-02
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
					if overDTLS || secure {
						other.wantReset(req.Token)
					} else {
						other.wantNoReset(req.Token)
					}
				}
			}
			if overDTLS { // the device's own DTLS identity
				rawDTLSPeer(t, "o", h.dtls, testclient.PSKConfig(cfg.PSKIdentity, cfg.PSKKey)).wantNoReset(req.Token)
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
