package coap

import (
	"context"
	"fmt"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/plgd-dev/go-coap/v3/message"
	"github.com/plgd-dev/go-coap/v3/message/codes"
	"github.com/plgd-dev/go-coap/v3/net/blockwise"
	"github.com/plgd-dev/go-coap/v3/udp/client"
)

// limited is newHarness with listeners that keep n peers without a
// registration.
func limited(t *testing.T, n int, mod ...func(*server.Config)) *harness {
	t.Helper()
	h := newHarness(t, mod...)
	_ = h.b.Close()
	h.b = New(h.srv, WithMaxUnregisteredPeers(n)) // closed by newHarness's cleanup
	a, err := h.b.ListenUDP("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	d, err := h.b.ListenDTLS("127.0.0.1:0", DTLSConfig{})
	if err != nil {
		t.Fatal(err)
	}
	h.addr, h.dtls = a.String(), d.String()
	return h
}

var lastMID atomic.Int32

// newPeer is rawPeer with message IDs of its own: the system soon gives the
// port of a closed socket to another one, which must not look like a repeat.
func (h *harness) newPeer(t *testing.T, ep string) *rawPeer {
	t.Helper()
	d := h.rawPeer(t, ep, false)
	d.mid = 2000 + lastMID.Add(10)%60000
	return d
}

// stranger sends m from a new address and returns the reply. Like a device, it
// sends m again if there is none: at the limit a new address is dropped without
// a trace while the peer before it is still busy (#1041).
func (h *harness) stranger(t *testing.T, m func(*rawPeer) message.Message) message.Message {
	t.Helper()
	d := h.newPeer(t, "stranger")
	defer d.conn.Close()
	return d.exchange(m(d))
}

func get(d *rawPeer) message.Message { return d.request(codes.GET, "none", nil) }

func (h *harness) mustRead(t *testing.T, ep string) {
	t.Helper()
	// Not h.ctx: its 20 s are for the whole test, and a spray alone can take that.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	r, err := h.srv.Read(ctx, ep, p("/3/0/0"), server.ReadOptions{})
	if err != nil || r.Code != codes.Content {
		t.Fatalf("Read of %s: %v %v", ep, r, err)
	}
}

func inUse() int64 {
	runtime.GC()
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return int64(m.HeapAlloc + m.StackInuse)
}

// Requests from many more addresses than the limit leave memory and goroutines
// bounded. A registered device keeps its connection and is served during and
// after it, and new devices can register.
func TestAddressSpray(t *testing.T) {
	h := limited(t, sprayLimit)
	d := h.rawPeer(t, "nosec", false)
	d.register("nosec")
	h.spray(t, []string{"nosec"}, func() {
		if r := d.exchange(d.request(codes.POST, "rd/"+mustReg(t, h, "nosec").ID, nil)); r.Code != codes.Changed {
			t.Fatalf("update: %v", r)
		}
	})
}

// Registered devices, whatever their security, can be asked something during
// and after it.
func TestReadDuringAddressSpray(t *testing.T) {
	h := limited(t, sprayLimit)
	cp := clientParams("c1")
	if err := h.b.EnableOSCORE().Put("oscore", cp.Reverse()); err != nil {
		t.Fatal(err)
	}
	key := []byte("0123456789abcdef")
	if err := h.srv.Security().Put(server.SecurityInfo{Endpoint: "dtls", PSKIdentity: "dtls", PSKKey: key}); err != nil {
		t.Fatal(err)
	}
	h.registered("nosec")
	pr, err := h.oscoreDevice(testclient.Config{Endpoint: "oscore"}, cp).Register(h.ctx)
	oscoreCode(t, pr, err, "2.01", true)
	r, err := h.device(testclient.Config{Endpoint: "dtls", PSKIdentity: "dtls", PSKKey: key}).Register(h.ctx)
	mustCode(t, r, err, "2.01")
	eps := []string{"nosec", "oscore", "dtls"}
	h.spray(t, eps, func() {
		for _, ep := range eps {
			h.mustRead(t, ep)
		}
	})
}

const sprayLimit = 100

// spray sends requests from many addresses, and now and then calls check. The
// devices eps must keep their connections.
func (h *harness) spray(t *testing.T, eps []string, check func()) {
	t.Helper()
	const limit, spray = sprayLimit, 4000
	conns := map[string]any{}
	for _, ep := range eps {
		conns[ep] = transportConn(t, h, ep)
	}
	goroutines, bytes := runtime.NumGoroutine(), inUse()
	for i := range spray {
		if r := h.stranger(t, get); r.Code != codes.NotFound {
			t.Fatalf("reply %v, want 4.04", r)
		}
		if i%500 != 499 {
			continue
		}
		check()
		ep := fmt.Sprintf("new-%d", i)
		h.newPeer(t, ep).register(ep)
	}
	const registered = spray / 500
	want := goroutines + 2*(limit+registered) + 20
	if !eventually(func() bool { return runtime.NumGoroutine() <= want }) {
		t.Errorf("%d goroutines after requests from %d addresses, want at most %d", runtime.NumGoroutine(), spray, want)
	}
	if want := limit + registered + len(eps); !eventually(func() bool { return h.openPeers() <= want }) {
		t.Errorf("%d peers, want at most %d", h.openPeers(), want)
	}
	if grown, want := inUse()-bytes, int64(12<<20); grown > want {
		t.Errorf("%d bytes more in use, want at most %d", grown, want)
	}
	check()
	for _, ep := range eps {
		if transportConn(t, h, ep) != conns[ep] {
			t.Errorf("%s has another connection", ep)
		}
	}
}

// Addresses that each start a block-wise request do not leave its blocks, and
// with them their connections, behind.
func TestAddressSprayWithBlock1(t *testing.T) {
	const limit = 10
	h := limited(t, limit)
	for range 20 * limit {
		if r := h.stranger(t, func(d *rawPeer) message.Message {
			return d.request(codes.POST, "rd", make([]byte, 512), blockOption(message.Block1, blockwise.SZX512, 0, true))
		}); r.Code != codes.Continue {
			t.Fatalf("reply %v, want 2.31", r)
		}
	}
	kept := func() int {
		h.b.block1.mu.Lock()
		defer h.b.block1.mu.Unlock()
		return len(h.b.block1.m)
	}
	if !eventually(func() bool { return kept() <= limit }) {
		t.Errorf("%d unfinished requests kept, want at most %d", kept(), limit)
	}
}

// One endpoint that registers from many addresses has one registered peer. The
// ones it leaves count towards the limit again and can be closed at once (#1007).
func TestRegisterFromManyAddresses(t *testing.T) {
	h := limited(t, 10)
	d := h.rawPeer(t, "other", false)
	d.register("other")
	h.registerFromManyAddresses(t)
	if transportConn(t, h, "other").closed() { // before the Update, which would make a new one
		t.Error("the connection of the registered device was closed")
	}
	if r := d.exchange(d.request(codes.POST, "rd/"+mustReg(t, h, "other").ID, nil)); r.Code != codes.Changed {
		t.Errorf("update: %v", r)
	}
}

func TestReadAfterRegisterFromManyAddresses(t *testing.T) {
	h := limited(t, 10)
	h.registered("other")
	h.registerFromManyAddresses(t)
	h.mustRead(t, "other")
}

// registerFromManyAddresses does so with a limit of 10 and one other device.
func (h *harness) registerFromManyAddresses(t *testing.T) {
	t.Helper()
	const limit = 10
	for range 20 * limit {
		h.newPeer(t, "dev").register("dev")
	}
	if !eventually(func() bool { return h.openPeers() <= limit+2 }) {
		t.Errorf("%d peers, want at most %d", h.openPeers(), limit+2)
	}
	h.stranger(t, get)
}

// A device is not closed while its Register is handled, however long that
// takes. If no peer can be closed a new address gets no answer, and leaves no
// trace, so that its retransmission is served once there is room.
func TestPeerLimitSparesBusyPeers(t *testing.T) { busyPeerAtLimit(t) }

func TestReadAfterBusyPeerAtLimit(t *testing.T) {
	h, d := busyPeerAtLimit(t)
	h.mustAnswer(t, d)
}

func busyPeerAtLimit(t *testing.T) (*harness, *rawPeer) {
	t.Helper()
	entered, release := make(chan struct{}), make(chan struct{})
	h := limited(t, 1, func(c *server.Config) {
		c.Authorize = func(string, server.Identity) bool { entered <- struct{}{}; <-release; return true }
	})
	d := h.rawPeer(t, "slow", false)
	d.send(d.request(codes.POST, "rd", []byte("</3/0>"), registerQuery("slow")...))
	<-entered
	h.idleCheck()
	s := h.rawPeer(t, "stranger", false)
	m := get(s)
	s.send(m)
	if r, ok := s.recv(300 * time.Millisecond); ok {
		t.Errorf("got %v with no peer to close, want no reply", r)
	}
	close(release)
	if r := d.mustRecv("Register response"); r.Code != codes.Created {
		t.Fatalf("register: %v", r)
	}
	s.send(m)
	s.mustRecv("reply to the retransmission")
	h.stranger(t, get) // closes s, not the registered device
	if transportConn(t, h, "slow").closed() {
		t.Error("the connection of a registered device was closed")
	}
	return h, d
}

// idleCheck is deviceConn.idleCheck for all peers.
func (h *harness) idleCheck() {
	h.b.peers.Range(func(k, _ any) bool { deviceConn{cc: k.(*client.Conn)}.idleCheck(h); return true })
	for _, l := range h.b.lean {
		l.CheckIdle(2 * idleClose)
	}
}

// slowStore holds up new registrations.
type slowStore struct {
	server.Store
	entered, release chan struct{}
}

func (s slowStore) Add(r *server.Registration) *server.Registration {
	s.entered <- struct{}{}
	<-s.release
	return s.Store.Add(r)
}

// A Register that waits for the store is not a registration yet: it counts
// towards the limit, or a spray of Registers would pass it while the store is
// slow.
func TestPeerLimitCountsUnfinishedRegisters(t *testing.T) {
	st := slowStore{server.NewMemoryStore(), make(chan struct{}, 10), make(chan struct{})}
	h := limited(t, 1, func(c *server.Config) { c.Store = st })
	d := h.rawPeer(t, "slow", false)
	d.send(d.request(codes.POST, "rd", []byte("</3/0>"), registerQuery("slow")...))
	<-st.entered
	s := h.newPeer(t, "stranger")
	s.send(get(s))
	if r, ok := s.recv(300 * time.Millisecond); ok {
		t.Errorf("got %v over the limit, want no reply", r)
	}
	close(st.release)
	if r := d.mustRecv("Register response"); r.Code != codes.Created {
		t.Fatalf("register: %v", r)
	}
	h.stranger(t, get)
	if transportConn(t, h, "slow").closed() {
		t.Error("the connection of a registered device was closed")
	}
}

// DTLS sessions without a registration are limited too.
func TestPeerLimitDTLS(t *testing.T) {
	h := limited(t, 2)
	d := h.rawPeer(t, "dev", true)
	d.register("dev")
	cc := transportConn(t, h, "dev")
	var guests []*rawPeer
	for i := range 6 {
		g := h.rawPeer(t, fmt.Sprintf("guest-%d", i), true)
		g.send(get(g))
		g.mustRecv("reply")
		guests = append(guests, g)
	}
	if !eventually(func() bool { return entries(&h.b.peers) == 3 }) {
		t.Errorf("%d sessions, want the registered one and 2 others", entries(&h.b.peers))
	}
	last := guests[len(guests)-1]
	last.register(last.ep)
	if cc.closed() || transportConn(t, h, "dev") != cc {
		t.Error("the session of the registered device was closed")
	}
}

// A Register that arrives on a DTLS session just after it was chosen to be
// closed has no effect: the device would be registered without a connection.
func TestRegisterOnPeerBeingClosed(t *testing.T) {
	h := limited(t, 1)
	d := h.rawPeer(t, "dev", true)
	d.send(get(d))
	d.mustRecv("reply")
	var p *coapPeer
	h.b.peers.Range(func(_, v any) bool { p = v.(*coapPeer); return false })
	if !eventually(p.cc.(*client.Conn).Idle) {
		t.Fatal("still busy")
	}
	evict, ok := p.limit.choose()
	if !ok || len(evict) != 1 || evict[0] != p {
		t.Fatalf("chose %v, %v; want the idle peer", evict, ok)
	}
	d.send(d.request(codes.POST, "rd", []byte("</3/0>"), registerQuery("dev")...))
	if r, ok := d.recv(300 * time.Millisecond); ok {
		t.Errorf("got %v, want no reply", r)
	}
	if _, ok := h.srv.Store().ByEndpoint("dev"); ok {
		t.Error("registered on a connection that is about to be closed")
	}
}

// Two endpoints on one address: the peer stays registered until both have left.
func TestPeerLimitTwoEndpointsOnOneAddress(t *testing.T) {
	h := limited(t, 1)
	d := h.rawPeer(t, "one", false)
	d.register("one")
	d.register("two")
	reg, _ := h.srv.Store().ByEndpoint("one")
	d.send(d.request(codes.DELETE, "rd/"+reg.ID, nil))
	if r := d.mustRecv("De-register response"); r.Code != codes.Deleted {
		t.Fatalf("de-register: %v", r)
	}
	h.stranger(t, get)
	h.stranger(t, get)
	if cc := transportConn(t, h, "two"); cc.closed() {
		t.Error("the connection of a registered device was closed")
	}
}

// A device whose registration ends counts as unregistered again.
func TestPeerLimitAfterDeregister(t *testing.T) {
	h := limited(t, 1)
	d := h.rawPeer(t, "dev", false)
	d.register("dev")
	reg, _ := h.srv.Store().ByEndpoint("dev")
	cc := transportConn(t, h, "dev")
	h.stranger(t, get)
	if cc.closed() {
		t.Fatal("a registered device was closed")
	}
	d.send(d.request(codes.DELETE, "rd/"+reg.ID, nil))
	if r := d.mustRecv("De-register response"); r.Code != codes.Deleted {
		t.Fatalf("de-register: %v", r)
	}
	h.stranger(t, get)
	h.stranger(t, get)
	if !eventually(func() bool { return cc.closed() }) {
		t.Error("the connection of a device that left is kept at the limit")
	}
}
