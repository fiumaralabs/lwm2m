package coap

import (
	"bytes"
	"net"
	"runtime"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/plgd-dev/go-coap/v3/message"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

// listenOn replaces the harness's UDP address by one of a new listener.
func (h *harness) listenOn(t *testing.T, addr string) *net.UDPAddr {
	t.Helper()
	a, err := h.b.ListenUDP(addr)
	if err != nil {
		t.Skipf("listen on %s: %v", addr, err)
	}
	h.addr = a.String()
	return a.(*net.UDPAddr)
}

// observed makes d answer an Observe of /3/0/0 and returns its token.
func (h *harness) observed(t *testing.T, d *rawPeer) (*server.Observation, message.Token) {
	t.Helper()
	type result struct {
		ob  *server.Observation
		err error
	}
	done := make(chan result, 1)
	go func() {
		ob, _, err := h.srv.Observe(h.ctx, "raw", p("/3/0/0"), server.ObserveOptions{})
		done <- result{ob, err}
	}()
	req := d.mustRecv("Observe request")
	m := notify(message.Acknowledgement, req.Token, req.MessageID, 1, "a")
	d.send(m)
	r := <-done
	if r.err != nil {
		t.Fatal(r.err)
	}
	return r.ob, req.Token
}

func notify(typ message.Type, tok message.Token, mid int32, seq uint32, value string) message.Message {
	return message.Message{Type: typ, Code: codes.Content, MessageID: mid, Token: tok, Payload: []byte(value),
		Options: message.Options{uintOption(message.Observe, seq), uintOption(message.ContentFormat, 0)}}
}

func (h *harness) noNotification(t *testing.T) {
	t.Helper()
	time.Sleep(100 * time.Millisecond)
	h.ev.mu.Lock()
	defer h.ev.mu.Unlock()
	for _, e := range h.ev.l {
		if n, ok := e.(server.Notification); ok {
			t.Fatalf("notification delivered: %+v", n.Response)
		}
	}
}

// The first message from a new source address (a NAT rebind) is a
// notification: it is delivered and answered there (#995).
func TestNotificationAfterRebind(t *testing.T) {
	for _, host := range []string{"127.0.0.1:0", "[::1]:0"} {
		for _, typ := range []message.Type{message.Confirmable, message.NonConfirmable} {
			t.Run(host+"/"+typ.String(), func(t *testing.T) {
				h := newHarness(t)
				h.listenOn(t, host)
				d := h.rawPeer(t, "raw", false)
				d.register("raw")
				ob, tok := h.observed(t, d)

				moved := h.rawPeer(t, "raw", false)
				moved.send(notify(typ, tok, 7000, 2, "b"))
				n := notification(t, h, ob)
				if len(n.Response.Nodes) != 1 || !n.Response.Nodes[0].Value.Equal(lwm2m.String("b")) {
					t.Fatalf("notification %+v", n.Response)
				}
				if typ == message.Confirmable {
					if m := moved.mustRecv("ACK at the new address"); m.Type != message.Acknowledgement || m.Code != codes.Empty || m.MessageID != 7000 {
						t.Fatalf("reply %v, want an empty ACK", m)
					}
				} else if m, ok := moved.recv(100 * time.Millisecond); ok {
					t.Fatalf("reply to a NON notification: %v", m)
				}
				if m, ok := d.recv(50 * time.Millisecond); ok {
					t.Fatalf("sent to the old address: %v", m)
				}

				// NoSec: the token does not move the registration.
				reg, _ := h.srv.Store().ByEndpoint("raw")
				if got := reg.Peer().RemoteAddr().String(); got != d.conn.LocalAddr().String() {
					t.Fatalf("registration moved to %s by a notification", got)
				}
				// A request from the new address does, here a Register.
				moved.register("raw")
				done := h.readAsync("raw")
				req := moved.mustRecv("Read request at the new address")
				moved.send(message.Message{Type: message.Acknowledgement, Code: codes.Content, MessageID: req.MessageID, Token: req.Token, Payload: []byte("x")})
				if err := <-done; err != nil {
					t.Fatal(err)
				}
			})
		}
	}
}

// As TestNotificationAfterRebind with OSCORE, where the Update that follows
// is accepted, so the device would not register and be observed again.
func TestOSCORENotificationAfterRebind(t *testing.T) {
	h := newHarness(t)
	o := h.b.EnableOSCORE()
	cp := clientParams("rebind")
	if err := o.Put("urn:dev:rebind", cp.Reverse()); err != nil {
		t.Fatal(err)
	}
	px := newProxy(t, h.addr)
	h.addr = px.Addr()
	c := h.oscoreDevice(testclient.Config{Endpoint: "urn:dev:rebind"}, cp)
	r, err := c.Register(h.ctx)
	oscoreCode(t, r, err, "2.01", true)
	ob, _, err := h.srv.Observe(h.ctx, "urn:dev:rebind", p("/3/0/9"), server.ObserveOptions{})
	if err != nil {
		t.Fatal(err)
	}
	req, _ := c.LastRequest()

	// The outer token is readable on the path; without the keys it is no use.
	stranger := h.rawPeer(t, "raw", false)
	stranger.send(notify(message.NonConfirmable, req.Token, 8000, 2, "7"))
	h.noNotification(t)

	px.rebind() // no c.Set after this: it also sends an unprotected notification
	if err := c.Notify(h.ctx, req.Token); err != nil {
		t.Fatal(err)
	}
	n := notification(t, h, ob)
	if len(n.Response.Nodes) != 1 || !n.Response.Nodes[0].Value.Equal(lwm2m.Integer(100)) {
		t.Fatalf("notification %+v", n.Response)
	}
	r, err = c.Do(h.ctx, codes.POST, "/rd/"+c.Location(), nil, nil, nil)
	oscoreCode(t, r, err, "2.04", true)
	resp, err := h.srv.Read(h.ctx, "urn:dev:rebind", p("/3/0/9"), server.ReadOptions{})
	mustResp(t, resp, err, "2.05")
}

// Only the token of an active observation lets an unknown address notify.
// Other notifications get a Reset, CON and NON alike.
//
// Proves: OBS-02
func TestUnknownAddressCannotNotify(t *testing.T) {
	h := newHarness(t)
	d := h.rawPeer(t, "raw", false)
	d.register("raw")
	_, tok := h.observed(t, d)
	stranger := h.rawPeer(t, "raw", false)
	for i, typ := range []message.Type{message.Confirmable, message.NonConfirmable} {
		mid := int32(8000 + i)
		guess := append(message.Token(nil), tok...)
		guess[0] ^= 1
		stranger.send(notify(typ, guess, mid, 2, "forged"))
		if m := stranger.mustRecv("Reset"); m.Type != message.Reset || m.Code != codes.Empty || m.MessageID != mid {
			t.Fatalf("reply %v, want Reset", m)
		}
	}
	// An ACK or Reset belongs to a request sent to that address: none was.
	stranger.send(notify(message.Acknowledgement, tok, 8002, 2, "forged"))
	stranger.send(message.Message{Type: message.Reset, Code: codes.Empty, MessageID: 8003})
	if m, ok := stranger.recv(100 * time.Millisecond); ok {
		t.Fatalf("reply to an ACK or Reset: %v", m)
	}
	h.noNotification(t)
	// The address holds no state that would let it act as the device.
	stranger.send(stranger.request(codes.POST, "rd/"+mustReg(t, h, "raw").ID, nil))
	if m := stranger.mustRecv("Update response"); m.Code != codes.NotFound {
		t.Fatalf("Update from an unknown address: %v, want 4.04", m)
	}
}

// The listener itself refuses strangers, so that they take no connection.
// (processUDP checks the token of a notification again.)
func TestUDPAdmission(t *testing.T) {
	l := &udpListener{known: func(tok []byte) bool { return string(tok) == "known" }}
	const con, non, ack, rst = 0x40, 0x50, 0x60, 0x70
	msg := func(typ, code byte, tok string) []byte {
		return append([]byte{typ | byte(len(tok)), code, 0, 1}, tok...)
	}
	for _, tc := range []struct {
		name          string
		b             []byte
		create, reset bool
	}{
		{"CON request", msg(con, 2, "x"), true, false},
		{"NON request", msg(non, 2, ""), true, false},
		{"CON notification", msg(con, 69, "known"), true, false},
		{"NON notification", msg(non, 69, "known"), true, false},
		{"NON error notification", msg(non, 132, "known"), true, false},
		{"CON unknown token", msg(con, 69, "other"), false, true},
		{"NON unknown token", msg(non, 69, "other"), false, true},
		{"CON no token", msg(con, 69, ""), false, true},
		{"ACK known token", msg(ack, 69, "known"), false, false},
		{"RST", msg(rst, 0, ""), false, false},
		{"ping", msg(con, 0, ""), false, true},
		{"CON token cut off", msg(con, 69, "known")[:6], false, true},
		{"NON token length 15", []byte{non | 15, 1, 0, 1}, false, false},
		{"version 2", []byte{0x80, 1, 0, 1}, false, false},
		{"short", []byte{con, 1, 0}, false, false},
		{"empty", nil, false, false},
	} {
		if create, reset := l.admit(tc.b); create != tc.create || reset != tc.reset {
			t.Errorf("%s: create %v, reset %v; want %v, %v", tc.name, create, reset, tc.create, tc.reset)
		}
	}
}

func mustReg(t *testing.T, h *harness, ep string) *server.Registration {
	t.Helper()
	reg, ok := h.srv.Store().ByEndpoint(ep)
	if !ok {
		t.Fatalf("%s is not registered", ep)
	}
	return reg
}

// A device accepts answers only from the address it sent to, so a listener on
// all addresses must answer from that one, not from the default of the route.
func TestReplySourceAddress(t *testing.T) {
	onServerAddresses(t, func(t *testing.T, h *harness) {
		h.rawPeer(t, "raw", false).register("raw") // connected: takes datagrams of that address only
		stranger := h.rawPeer(t, "raw", false)
		stranger.send(notify(message.Confirmable, message.Token{1}, 7001, 2, "b"))
		stranger.mustRecv("Reset")
	})
}

// The same for requests to the device and for the ACK of a notification.
func TestRequestSourceAddress(t *testing.T) {
	onServerAddresses(t, func(t *testing.T, h *harness) {
		d := h.rawPeer(t, "raw", false)
		d.register("raw")
		ob, tok := h.observed(t, d) // sent by the server first
		moved := h.rawPeer(t, "raw", false)
		moved.send(notify(message.Confirmable, tok, 7000, 2, "b"))
		notification(t, h, ob)
		moved.mustRecv("ACK")
	})
}

// onServerAddresses runs f with devices that connect to different addresses of
// a listener on all addresses.
func onServerAddresses(t *testing.T, f func(*testing.T, *harness)) {
	for _, tc := range []struct{ listen, dst string }{
		{"0.0.0.0:0", "127.0.0.2"},
		{":0", "127.0.0.2"}, // dual-stack
		{":0", "127.0.0.1"},
		{":0", "::1"},
	} {
		t.Run(tc.listen+" "+tc.dst, func(t *testing.T) {
			if tc.dst == "127.0.0.2" && runtime.GOOS != "linux" {
				t.Skip("only Linux has all of 127.0.0.0/8 on the loopback interface")
			}
			h := newHarness(t)
			a := h.listenOn(t, tc.listen)
			h.addr = (&net.UDPAddr{IP: net.ParseIP(tc.dst), Port: a.Port}).String()
			f(t, h)
		})
	}
}

// Datagrams above the usual MTU arrive when IP fragments them.
func TestLargeUDPDatagram(t *testing.T) {
	h := newHarness(t)
	d := h.rawPeer(t, "raw", false)
	links := append([]byte("</3/0>"), bytes.Repeat([]byte(",</3303/0>"), 300)...)
	for range 2 { // the first message of a peer, and a later one
		d.send(d.request(codes.POST, "rd", links, registerQuery("raw")...))
		if r := d.mustRecv("Register response"); r.Code != codes.Created {
			t.Fatalf("register: %v", r)
		}
	}
}
