package coap

import (
	"bytes"
	"net"
	"net/netip"
	"runtime"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/server"
	"github.com/plgd-dev/go-coap/v3/message"
	"github.com/plgd-dev/go-coap/v3/message/codes"
	"github.com/plgd-dev/go-coap/v3/net/blockwise"
	"github.com/plgd-dev/go-coap/v3/udp/coder"
)

// Which addresses the server keeps, and what happens when a device changes
// its address in the middle of something (#976, design §1.1, §2.2, §2.3).

// openPeers is how many addresses the binding keeps state for. This and
// held.idle, the idle limit, are all these tests use of the transport's inside.
// On go-coap it misses a connection in the listener that never got a message
// through (TestUDPAdmission covers that).
func (h *harness) openPeers() int {
	n := entries(&h.b.peers)
	for _, l := range h.b.lean {
		n += l.Peers()
	}
	return n
}

// First bytes of a datagram, without a token.
const con, non, acked, rst = 0x40, 0x50, 0x60, 0x70

// datagram is a message without options, with message ID 0x1234.
func rawDatagram(typ, code byte, tok string) []byte {
	return append([]byte{typ | byte(len(tok)), code, 0x12, 0x34}, tok...)
}

type firstDatagram struct {
	name        string
	b           []byte
	peer, reset bool
}

// What the first datagram from an address leads to, on a socket.
func TestFirstDatagramFromAddress(t *testing.T) {
	msg := rawDatagram
	newHarness(t).firstDatagrams(t, []firstDatagram{
		{"CON request", msg(con, 1, "x"), true, false},
		{"NON request", msg(non, 1, "x"), true, false},
		{"CON unknown token", msg(con, 69, "other"), false, true},
		{"CON no token", msg(con, 69, ""), false, true},
		{"ping", msg(con, 0, ""), false, true},
		{"CON reserved code", msg(con, 0xe1, ""), false, true},
		{"CON token cut off", msg(con, 69, "known")[:6], false, true},
		{"ACK", msg(acked, 69, "other"), false, false},
		{"RST", msg(rst, 0, ""), false, false},
		{"NON token length 15", []byte{non | 15, 1, 0, 1}, false, false},
		{"version 2", []byte{0x80, 1, 0, 1}, false, false},
		{"short", []byte{con, 1, 0}, false, false},
		{"empty", nil, false, false},
	})
}

// As above, with the token of an active observation. (The other rules for a
// notification: TestNotificationAfterRebind and TestUnknownAddressCannotNotify.)
func TestFirstNotificationFromAddress(t *testing.T) {
	h := newHarness(t)
	d := h.rawPeer(t, "raw", false)
	d.register("raw")
	_, tok := h.observed(t, d)
	h.firstDatagrams(t, []firstDatagram{
		{"NON error notification", rawDatagram(non, 132, string(tok)), true, false},
		{"ACK known token", rawDatagram(acked, 69, string(tok)), false, false},
	})
}

// firstDatagrams sends each datagram from an address of its own.
func (h *harness) firstDatagrams(t *testing.T, l []firstDatagram) {
	t.Helper()
	for _, tc := range l {
		before := h.openPeers()
		stranger := h.rawPeer(t, "raw", false)
		if _, err := stranger.conn.Write(tc.b); err != nil {
			t.Fatal(err)
		}
		m, replied := stranger.recv(100 * time.Millisecond)
		if reset := replied && m.Type == message.Reset && m.MessageID == 0x1234; reset != tc.reset || replied && !reset && !tc.peer {
			t.Errorf("%s: reply %v (%v), want a Reset: %v", tc.name, m, replied, tc.reset)
		}
		if peer := h.openPeers() > before; peer != tc.peer {
			t.Errorf("%s: peer kept: %v, want %v", tc.name, peer, tc.peer)
		}
	}
}

// A silent address without a registration is forgotten, and served again when
// it returns from the same port. A registered device is kept.
func TestIdleUDPPeers(t *testing.T) {
	t.Parallel()
	idlePeers(t)
}

// The server can still ask the registered device something.
func TestReadAfterIdleTime(t *testing.T) {
	t.Parallel()
	h, d := idlePeers(t)
	h.mustAnswer(t, d)
}

// idlePeers returns a registered device that has been silent for more than the
// idle time.
func idlePeers(t *testing.T) (*harness, *rawPeer) {
	t.Helper()
	h := newHarness(t)
	h.b.held.idle = 100 * time.Millisecond
	h.listenOn(t, "127.0.0.1:0")
	d, guest := h.rawPeer(t, "raw", false), h.rawPeer(t, "guest", false)
	d.register("raw")
	guest.settle()
	if n := h.openPeers(); n != 2 {
		t.Fatalf("%d peers, want 2", n)
	}
	for end := time.Now().Add(12 * time.Second); h.openPeers() != 1; { // checked every 4 s
		if time.Now().After(end) {
			t.Fatalf("%d peers after the idle time, want 1", h.openPeers())
		}
		time.Sleep(50 * time.Millisecond)
	}
	time.Sleep(4500 * time.Millisecond) // one more check
	if n := h.openPeers(); n != 1 {
		t.Errorf("%d peers, want the registered one", n)
	}
	guest.register("guest")
	guest.settle()
	return h, d
}

// A malformed CON from a known device gets a Reset (RFC 7252 §4.2), and the
// device stays usable.
//
// Proves: COAP-06
func TestMalformedCONGetsReset(t *testing.T) {
	overUDPAndDTLS(t, 5*time.Second, func(_ *testing.T, _ *harness, d *rawPeer) {
		d.resetByMalformedCON()
		d.settle()
	})
}

func TestReadAfterMalformedCON(t *testing.T) {
	overUDPAndDTLS(t, 5*time.Second, func(t *testing.T, h *harness, d *rawPeer) {
		d.resetByMalformedCON()
		h.mustAnswer(t, d)
	})
}

func (p *rawPeer) resetByMalformedCON() {
	p.t.Helper()
	if _, err := p.conn.Write([]byte{con | 15, 0x01, 0x12, 0x34}); err != nil { // reserved token length 15
		p.t.Fatal(err)
	}
	if m := p.mustRecv("Reset"); m.Type != message.Reset || m.Code != codes.Empty || m.MessageID != 0x1234 {
		p.t.Errorf("got %v, want a Reset of %d", m, 0x1234)
	}
}

// Listening on a group gives an IPv4 socket on all addresses. One on 0.0.0.0
// is [::] in Go, which does not get 224.0.0.1 on Linux.
func TestMulticastRequestIsIgnored(t *testing.T) {
	groupRequestIsIgnored(t, "224.0.0.1:0", "224.0.0.1")
}

func TestBroadcastRequestIsIgnored(t *testing.T) {
	if DefaultUDPTransport == UDPGoCoAP {
		t.Skip("https://github.com/fiumaralabs/lwm2m/issues/1012: accepted on Linux")
	}
	groupRequestIsIgnored(t, "0.0.0.0:0", "127.255.255.255")
}

// groupRequestIsIgnored sends a Register to group, which must do nothing on a
// server that listens on listen.
func groupRequestIsIgnored(t *testing.T, listen, group string) {
	// received reports whether this machine delivers datagrams sent to group
	// to a socket like that of the server.
	received := func() bool {
		c, err := net.ListenPacket("udp", listen)
		if err != nil {
			return false
		}
		defer c.Close()
		out, err := net.Dial("udp4", netip.AddrPortFrom(netip.MustParseAddr(group), uint16(c.LocalAddr().(*net.UDPAddr).Port)).String())
		if err != nil {
			return false
		}
		defer out.Close()
		_, _ = out.Write([]byte("x"))
		_ = c.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
		_, _, err = c.ReadFrom(make([]byte, 10))
		return err == nil
	}
	if !received() {
		t.Skipf("%s is not delivered on this machine", group)
	}
	h := newHarness(t)
	a := h.listenOn(t, listen)
	h.addr = (&net.UDPAddr{IP: net.ParseIP(group), Port: a.Port}).String()
	g := h.rawPeer(t, "group", false)
	g.send(g.request(codes.POST, "rd", []byte("</3/0>"), registerQuery("group")...))
	h.addr = (&net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: a.Port}).String()
	d := h.rawPeer(t, "raw", false)
	d.register("raw")
	d.settle()
	time.Sleep(200 * time.Millisecond) // peers are served in parallel, so d does not wait for group
	if _, ok := h.srv.Store().ByEndpoint("group"); ok {
		t.Errorf("a Register sent to %s was accepted", group)
	}
	if n := h.openPeers(); n != 1 {
		t.Errorf("%d peers, want 1", n)
	}
}

// A device that uses two addresses of the server from one port is two peers:
// equal message IDs do not make a request a duplicate, and each is answered
// from the address it was sent to.
func TestOneDeviceOnTwoServerAddresses(t *testing.T) { onTwoServerAddresses(t, false) }

// Each registration is served from the address it was made on.
func TestReadOnTwoServerAddresses(t *testing.T) { onTwoServerAddresses(t, true) }

func onTwoServerAddresses(t *testing.T, read bool) {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("only Linux has all of 127.0.0.0/8 on the loopback interface")
	}
	h := newHarness(t)
	a := h.listenOn(t, "0.0.0.0:0")
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	send := func(to *net.UDPAddr, m message.Message) {
		t.Helper()
		buf := make([]byte, 1024)
		n, err := coder.DefaultCoder.Encode(m, buf)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.WriteToUDP(buf[:n], to); err != nil {
			t.Fatal(err)
		}
	}
	recv := func(from *net.UDPAddr) message.Message {
		t.Helper()
		buf := make([]byte, 1024)
		_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
		n, src, err := c.ReadFromUDP(buf)
		if err != nil {
			t.Fatal(err)
		}
		if !src.IP.Equal(from.IP) || src.Port != from.Port {
			t.Fatalf("answer from %v, want %v", src, from)
		}
		return decode(t, buf[:n])
	}
	eps := []string{"one", "two"}
	addrs := []*net.UDPAddr{{IP: net.IPv4(127, 0, 0, 1), Port: a.Port}, {IP: net.IPv4(127, 0, 0, 2), Port: a.Port}}
	for i, ep := range eps {
		m := (&rawPeer{mid: 1000}).request(codes.POST, "rd", []byte("</3/0>"), registerQuery(ep)...)
		send(addrs[i], m)
		if r := recv(addrs[i]); r.Code != codes.Created {
			t.Fatalf("register %s: %v", ep, r)
		}
	}
	if n := h.openPeers(); n != 2 {
		t.Errorf("%d peers, want 2", n)
	}
	for i, ep := range eps {
		mustReg(t, h, ep)
		if !read {
			continue
		}
		done := h.readAsync(ep)
		send(addrs[i], ack(recv(addrs[i]), "x"))
		if err := <-done; err != nil {
			t.Errorf("Read of %s: %v", ep, err)
		}
	}
}

// An endpoint with an OSCORE context is refused without OSCORE: 4.01, and
// nothing changes. No protected request is involved, so that a transport
// without OSCORE must pass this too.
//
// Proves: OSC-08
func TestPlainRequestsForOSCOREEndpoint(t *testing.T) {
	overUDPAndDTLS(t, 5*time.Second, func(t *testing.T, h *harness, d *rawPeer) {
		reg := mustReg(t, h, "raw") // before it got a context
		if err := h.b.EnableOSCORE().Put("raw", clientParams("raw").Reverse()); err != nil {
			t.Fatal(err)
		}
		d.settle()
		before := h.effects()
		for _, m := range []message.Message{
			d.request(codes.POST, "rd", []byte("</3/0>"), registerQuery("raw")...),
			d.request(codes.POST, "rd/"+reg.ID, nil, message.Option{ID: message.URIQuery, Value: []byte("lt=60")}),
			d.request(codes.DELETE, "rd/"+reg.ID, nil),
		} {
			if r := d.exchange(m); r.Code != codes.Unauthorized {
				t.Errorf("%v: %v, want 4.01", m, r)
			}
		}
		d.settle()
		if now := mustReg(t, h, "raw"); now.ID != reg.ID || now.Lifetime != reg.Lifetime {
			t.Errorf("registration %s with lifetime %v, was %s with %v", now.ID, now.Lifetime, reg.ID, reg.Lifetime)
		}
		if got := h.effects(); got["register"] != before["register"] || got["update"] != before["update"] {
			t.Errorf("effects %v, want %v", got, before)
		}
	})
}

// registerQueued registers d in queue mode, where requests wait their turn.
func (p *rawPeer) registerQueued() {
	p.t.Helper()
	m := p.request(codes.POST, "rd", []byte("</3/0>,</5/0>"), append(registerQuery(p.ep), message.Option{ID: message.URIQuery, Value: []byte("Q")})...)
	if r := p.exchange(m); r.Code != codes.Created {
		p.t.Fatalf("register: %v", r)
	}
}

// The address of a device changes (a NAT rebind) while it is asked something.
// It registers again, as NoSec requires. The request in flight fails, and the
// one that waited behind it goes to the new address.
func TestRebindDuringRequest(t *testing.T) {
	want := numbered(1500)
	for _, tc := range []struct {
		name  string
		start func(h *harness, d *rawPeer) <-chan result
		got   func(d *rawPeer) // the device's side, until the rebind
	}{
		{"read", func(h *harness, d *rawPeer) <-chan result {
			return async(func() (*server.Response, error) {
				return h.srv.Read(h.ctx, "raw", p("/3/0/0"), server.ReadOptions{})
			})
		}, func(d *rawPeer) { d.mustRecv("Read request") }},
		{"block transfer", func(h *harness, _ *rawPeer) <-chan result { return h.write(want) }, func(d *rawPeer) {
			m := d.mustRecv("first block")
			d.send(message.Message{Type: message.Acknowledgement, Code: codes.Continue, MessageID: m.MessageID, Token: m.Token,
				Options: message.Options{blockOption(message.Block1, blockwise.SZX512, 0, true)}})
			d.mustRecv("second block")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, func(c *server.Config) { c.RequestTimeout = 3 * time.Second })
			px, d := h.through(t, "raw")
			d.registerQueued()
			old := tc.start(h, d)
			tc.got(d)
			queued := h.write(want)
			d.silent(200 * time.Millisecond) // one at a time

			px.rebind()
			d.registerQueued()
			if got := mustReg(t, h, "raw").Peer().RemoteAddr().String(); got != px.UpstreamAddr() {
				t.Fatalf("registered at %s, want %s", got, px.UpstreamAddr())
			}
			_, body := d.receive(blockwise.SZX512, codes.Changed, "")
			if !bytes.Equal(body, want) {
				t.Errorf("the device got %d bytes, want %d", len(body), len(want))
			}
			if o := <-old; o.err == nil {
				t.Errorf("the request sent to the old address succeeded: %+v", o.r)
			}
			o := <-queued
			mustResp(t, o.r, o.err, "2.04")
		})
	}
}
