package coap

import (
	"fmt"
	"net"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/internal/coapudp"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/plgd-dev/go-coap/v3/message"
	"github.com/plgd-dev/go-coap/v3/message/codes"
	"github.com/plgd-dev/go-coap/v3/message/pool"
)

// The lean UDP transport (#976): what only it has to do. The tests that both
// transports must pass are in udp_*_test.go and peerlimit_test.go; the build tag
// leanudp runs them on this one.

func init() { coapudp.Poison = true }

// onTransport is newHarness with transport u on plain UDP.
func onTransport(t *testing.T, u UDPTransport, mod ...func(*server.Config)) *harness {
	t.Helper()
	h := newHarness(t, mod...)
	_ = h.b.Close()
	h.b = New(h.srv, WithUDPTransport(u)) // closed by newHarness's cleanup
	h.listenOn(t, "127.0.0.1:0")
	return h
}

// The option selects the transport, and without it the build tag does: a wrong
// test setup must not run on the other one unnoticed.
func TestUDPTransportInUse(t *testing.T) {
	for _, tc := range []struct {
		opts []Option
		want UDPTransport
	}{
		{nil, DefaultUDPTransport},
		{[]Option{WithUDPTransport(UDPGoCoAP)}, UDPGoCoAP},
		{[]Option{WithUDPTransport(UDPLean)}, UDPLean},
	} {
		srv := server.New(server.Config{})
		b := New(srv, tc.opts...)
		if _, err := b.ListenUDP("127.0.0.1:0"); err != nil {
			t.Fatal(err)
		}
		got := UDPGoCoAP
		if len(b.lean) == 1 && len(b.servers) == 0 {
			got = UDPLean
		}
		if got != tc.want {
			t.Errorf("%d options: %s, want %s", len(tc.opts), got, tc.want)
		}
		_ = b.Close()
		if _, err := b.ListenUDP("127.0.0.1:0"); err == nil {
			t.Errorf("%s: listens after Close", tc.want)
		}
		_ = srv.Close()
	}
	srv := server.New(server.Config{})
	defer srv.Close()
	if _, err := New(srv, WithUDPTransport("other")).ListenUDP("127.0.0.1:0"); err == nil {
		t.Error("an unknown transport was accepted")
	}
}

func uriRequest(code codes.Code, path []string, query ...string) *message.Message {
	m := &message.Message{Code: code}
	for _, s := range path {
		m.Options = append(m.Options, message.Option{ID: message.URIPath, Value: []byte(s)})
	}
	for _, s := range query {
		m.Options = append(m.Options, message.Option{ID: message.URIQuery, Value: []byte(s)})
	}
	return m
}

func TestClassify(t *testing.T) {
	path := func(s ...string) []string { return s }
	for _, tc := range []struct {
		m        *message.Message
		register bool
		name     string
	}{
		{uriRequest(codes.POST, path("rd"), "lt=1", "ep=dev"), true, "dev"},
		{uriRequest(codes.POST, path("", "rd", ""), "ep=dev"), true, "dev"}, // as the core reads it
		{uriRequest(codes.POST, path("rd"), "lt=1"), true, ""},
		{uriRequest(codes.POST, path("rd")), true, ""},
		{uriRequest(codes.PUT, path("rd"), "ep=dev"), false, ""},
		{uriRequest(codes.POST, path("rd", "abc"), "ep=dev"), false, "abc"},
		{uriRequest(codes.DELETE, path("rd", "abc")), false, "abc"},
		{uriRequest(codes.GET, path("rd", "abc")), false, ""},
		{uriRequest(codes.POST, path("rd", "abc", "d")), false, ""},
		{uriRequest(codes.POST, path("dp")), false, ""},
		{uriRequest(codes.POST, nil), false, ""},
	} {
		if register, name := classify(tc.m); register != tc.register || name != tc.name {
			t.Errorf("%v: %v %q, want %v %q", tc.m, register, name, tc.register, tc.name)
		}
	}
}

// The core gets the same request from both transports.
func TestRequestFrom(t *testing.T) {
	for _, m := range []*message.Message{
		uriRequest(codes.POST, []string{"rd"}, "ep=dev", "lt=300", "lwm2m=1.1", "b=U", "Q", "sms=1"),
		uriRequest(codes.POST, []string{"rd", "a/b"}),
		uriRequest(codes.POST, []string{"rd", "\xff"}),
		uriRequest(codes.POST, []string{"", "rd", ""}),
		uriRequest(codes.GET, nil),
		{Code: codes.POST, Token: message.Token{1, 2}, MessageID: 65535, Payload: []byte("x"), Options: message.Options{
			uintOption(message.Observe, 1), {ID: message.URIPath, Value: []byte("dp")},
			uintOption(message.ContentFormat, 40), uintOption(message.Accept, 110)}},
	} {
		pm := pool.NewMessage(t.Context())
		pm.SetMessageID(m.MessageID)
		pm.SetToken(m.Token)
		want, err := poolFromMessage(pm, *m)
		if err != nil {
			t.Fatal(err)
		}
		got := requestFrom(m)
		if len(want.Query) == 0 && len(got.Query) == 0 {
			want.Query, got.Query = nil, nil
		}
		if len(want.Token) == 0 && len(got.Token) == 0 {
			want.Token, got.Token = nil, nil
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%v:\n got %+v\nwant %+v", m, got, want)
		}
	}
}

// What the lean transport does not support yet is refused and has no effect
// (design §2.8).
func TestLeanRefusals(t *testing.T) {
	h := onTransport(t, UDPLean)
	var mu sync.Mutex
	var reasons []string
	h.b.onRefused = func(r string) { mu.Lock(); reasons = append(reasons, r); mu.Unlock() }
	h.listenOn(t, "127.0.0.1:0")
	d := h.rawPeer(t, "raw", false)
	register := registerQuery("raw")
	block1 := uintOption(message.Block1, 0x05)
	oscoreOption := message.Option{ID: 9, Value: []byte{9, 0, 1}}
	for _, tc := range []struct {
		opt  message.Option
		diag string
	}{{block1, "Block1"}, {oscoreOption, "OSCORE"}} {
		m := d.request(codes.POST, "rd", []byte("</3/0>,</4/0>,</5/0>"), append(register[:len(register):len(register)], tc.opt)...)
		d.send(m)
		if r, ok := d.reply(m, 3e9); !ok || r.Code != codes.BadOption || !strings.Contains(string(r.Payload), tc.diag) {
			t.Errorf("%s: %v, want 4.02 that names it", tc.diag, r)
		}
		m = d.request(codes.POST, "rd", []byte("</3/0>"), append(register[:len(register):len(register)], tc.opt)...)
		m.Type = message.NonConfirmable
		d.send(m)
		if r, ok := d.recv(1e8); ok {
			t.Errorf("%s as a NON: %v, want nothing", tc.diag, r)
		}
	}
	if _, ok := h.srv.Store().ByEndpoint("raw"); ok || h.openPeers() != 0 {
		t.Errorf("registered: %v, %d peers; want no effect", ok, h.openPeers())
	}
	d.register("raw")
	if _, err := h.srv.Read(h.ctx, "raw", p("/3/0/0"), server.ReadOptions{}); err == nil || !strings.Contains(err.Error(), "lean UDP transport") {
		t.Errorf("Read: %v, want an error that names the transport", err)
	}
}

// A Register that waited 60 s in the transport's queue gets 5.03 and has no
// effect, although the core has a free slot.
func TestLeanRegisterTooLate(t *testing.T) {
	h := onTransport(t, UDPLean)
	p := &coapudp.Peer{}
	p.Value = &leanPeer{p: p, addr: &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 1}, id: server.Identity{Mode: server.ModeNoSec, Addr: "127.0.0.1:1"}}
	m := uriRequest(codes.POST, []string{"rd"}, "ep=late", "lt=300", "lwm2m=1.1")
	m.Payload = []byte("</3/0>")
	if r, _ := h.b.serveLean(p, m, time.Now().Add(-61*time.Second)); r.Code != codes.ServiceUnavailable {
		t.Errorf("after 61 s: %v, want 5.03", r.Code)
	}
	if _, ok := h.srv.Store().ByEndpoint("late"); ok {
		t.Error("registered")
	}
}

// The number of goroutines does not depend on the number of devices.
func TestLeanGoroutines(t *testing.T) {
	h := onTransport(t, UDPLean)
	few := 0
	const n = 1000
	for i := range n {
		ep := fmt.Sprint("dev-", i)
		h.newPeer(t, ep).register(ep) // its socket stays open, so no two devices share an address
		if i == 9 {
			few = runtime.NumGoroutine()
		}
	}
	if got := runtime.NumGoroutine(); got > few+3 { // a worker may start for a follow-up action that is late
		t.Errorf("%d goroutines with %d devices, %d with 10", got, n, few)
	}
	if got := h.openPeers(); got != n {
		t.Errorf("%d peers, want %d", got, n)
	}
}

// Peers and what they remember are gone after the devices have left.
func TestLeanForgetsDevices(t *testing.T) {
	h := onTransport(t, UDPLean)
	for i := range 50 {
		d := h.newPeer(t, fmt.Sprint("dev-", i))
		d.register(d.ep)
		if r := d.exchange(d.request(codes.DELETE, "rd/"+mustReg(t, h, d.ep).ID, nil)); r.Code != codes.Deleted {
			t.Fatalf("de-register: %v", r)
		}
		d.settle()
	}
	l := h.b.lean[len(h.b.lean)-1]
	l.CheckIdle(20e9)
	if n := l.Peers(); n != 50 {
		t.Errorf("%d peers after 20 s, want 50: a copy of a request that had an effect can still come", n)
	}
	// The check skips a peer whose worker is not done yet, which can be after the
	// device has its reply, and is repeated, as the listener does.
	if !eventually(func() bool { l.CheckIdle(250e9); return l.Peers() == 0 && l.Memory() == 0 }) {
		t.Errorf("%d peers and %d bytes after the lifetime, want none", l.Peers(), l.Memory())
	}
}

// Each copy of a CON is counted, and nothing else.
func TestLeanDuplicateCallback(t *testing.T) {
	h := onTransport(t, UDPLean)
	copies := make(chan struct{}, 10)
	h.b.onDuplicate = func() { copies <- struct{}{} }
	h.listenOn(t, "127.0.0.1:0")
	d := h.rawPeer(t, "raw", false)
	for _, typ := range []message.Type{message.Confirmable, message.NonConfirmable} {
		m := d.request(codes.GET, "none", nil)
		m.Type = typ
		for range 3 {
			d.send(m)
			d.mustRecv("reply")
		}
	}
	d.settle()
	if n := len(copies); n != 2 {
		t.Errorf("%d copies counted, want 2", n)
	}
}
