package coap

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/security/oscore"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/plgd-dev/go-coap/v3/message/codes"
	"github.com/plgd-dev/go-coap/v3/udp/client"
)

// deviceConn is what the UDP or DTLS transport keeps for one device.
// Comparable: the same device has the same one until it is closed.
type deviceConn struct {
	cc   *client.Conn // go-coap
	lean *leanPeer    // or the lean transport
}

func (c deviceConn) closed() bool {
	if c.lean != nil {
		return c.lean.p.Gone()
	}
	return c.cc.Context().Err() != nil
}

// idleCheck runs the transport's periodic check as if the device had been
// silent for longer than idleClose.
func (c deviceConn) idleCheck(h *harness) {
	if c.lean != nil {
		for _, l := range h.b.lean {
			l.CheckIdle(2 * idleClose)
		}
		return
	}
	c.cc.CheckExpirations(time.Now().Add(2 * idleClose))
}

// transportConn returns the transport's state under a registration.
func transportConn(t *testing.T, h *harness, ep string) deviceConn {
	t.Helper()
	reg, ok := h.srv.Store().ByEndpoint(ep)
	if !ok {
		t.Fatalf("%s is not registered", ep)
	}
	peer := reg.Peer()
	if op, ok := peer.(*oscorePeer); ok {
		peer = op.base
	}
	if p, ok := peer.(*leanPeer); ok {
		return deviceConn{lean: p}
	}
	return deviceConn{cc: peer.(*coapPeer).cc.(*client.Conn)}
}

// A silent device stays reachable until its registration ends, whatever its
// security mode; then its connection is closed (#1005).
func TestIdleDeviceReachableForLifetime(t *testing.T) {
	const ep = "dev"
	psk := testclient.Config{Endpoint: ep, PSKIdentity: "id", PSKKey: []byte("0123456789abcdef")}
	for _, tc := range []struct {
		name   string
		cfg    testclient.Config
		oscore bool
	}{
		{"NoSec", testclient.Config{Endpoint: ep}, false},
		{"OSCORE", testclient.Config{Endpoint: ep}, true},
		{"DTLS", psk, false},
		{"OSCORE over DTLS", psk, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, func(c *server.Config) { c.ExpiryCheck = 10 * time.Millisecond })
			if tc.cfg.PSKIdentity != "" {
				if err := h.srv.Security().Put(server.SecurityInfo{Endpoint: ep, PSKIdentity: tc.cfg.PSKIdentity, PSKKey: tc.cfg.PSKKey}); err != nil {
					t.Fatal(err)
				}
			}
			var register func(context.Context) error
			if tc.oscore {
				cp := clientParams("c1")
				if err := h.b.EnableOSCORE().Put(ep, cp.Reverse()); err != nil {
					t.Fatal(err)
				}
				c := h.oscoreDevice(tc.cfg, cp)
				register = func(ctx context.Context) error { return second(c.Register(ctx)) }
			} else {
				c := h.device(tc.cfg)
				register = func(ctx context.Context) error { return second(c.Register(ctx)) }
			}
			if err := register(h.ctx); err != nil {
				t.Fatal(err)
			}
			cc := transportConn(t, h, ep)
			if !eventually(func() bool { reg, _ := h.srv.Store().ByEndpoint(ep); return h.srv.Registered(reg.Peer()) }) {
				t.Fatal("registration not tracked")
			}

			for range 3 {
				cc.idleCheck(h)
			}
			r, err := h.srv.Read(h.ctx, ep, p("/3/0/0"), server.ReadOptions{})
			mustResp(t, r, err, "2.05")

			h.clock.Add(10 * 365 * 24 * time.Hour) // past the lifetime
			h.ev.wait(t, func(e server.Event) bool {
				d, ok := e.(server.Deregistered)
				return ok && d.Reason == server.ReasonExpired
			})
			// The check skips a connection that is still busy with the Read, and is
			// repeated, as the listener does.
			if !eventually(func() bool { cc.idleCheck(h); return cc.closed() }) {
				t.Error("connection still open after the registration expired")
			}
		})
	}
}

// A connection stays open while idle for any registered OSCORE endpoint on
// it, not only for the one seen last (#1005).
func TestIdleConnectionOfTwoOSCOREEndpoints(t *testing.T) {
	h := newHarness(t)
	o := h.b.EnableOSCORE()
	cp, cp2 := clientParams("c1"), clientParams("c2")
	for ep, params := range map[string]oscore.Params{"dev": cp, "other": cp2} {
		if err := o.Put(ep, params.Reverse()); err != nil {
			t.Fatal(err)
		}
	}
	c := h.oscoreDevice(testclient.Config{Endpoint: "dev"}, cp)
	r, err := c.Register(h.ctx)
	oscoreCode(t, r, err, "2.01", true)
	cc := transportConn(t, h, "dev")
	reg, _ := h.srv.Store().ByEndpoint("dev")
	if !eventually(func() bool { return h.srv.Registered(reg.Peer()) }) {
		t.Fatal("registration not tracked")
	}

	// The second endpoint sends a request, but does not register.
	ctx, err := oscore.New(cp2)
	if err != nil {
		t.Fatal(err)
	}
	r, err = testclient.NewOSCOREOn(c.Client, ctx).Do(h.ctx, codes.GET, "/none", nil, nil, nil)
	oscoreCode(t, r, err, "4.04", true)
	peers := &reg.Peer().(*oscorePeer).base.(*coapPeer).protected
	peers.mu.Lock()
	l := slices.Clone(peers.l)
	peers.mu.Unlock()
	if len(l) != 2 || l[0] != reg.Peer() || h.srv.Registered(l[1]) {
		t.Fatalf("%d OSCORE peers on the connection, want the registered one and then the other", len(l))
	}

	for range 3 {
		cc.idleCheck(h)
	}
	resp, err := h.srv.Read(h.ctx, "dev", p("/3/0/0"), server.ReadOptions{})
	mustResp(t, resp, err, "2.05")
}

// A device that registers again on the same connection with a new OSCORE
// context stays reachable on it while idle.
func TestIdleOSCOREDeviceAfterKeyChange(t *testing.T) {
	h := newHarness(t)
	o := h.b.EnableOSCORE()
	cp := clientParams("c1")
	if err := o.Put("dev", cp.Reverse()); err != nil {
		t.Fatal(err)
	}
	c := h.oscoreDevice(testclient.Config{Endpoint: "dev"}, cp)
	r, err := c.Register(h.ctx)
	oscoreCode(t, r, err, "2.01", true)
	first := transportConn(t, h, "dev")

	cp = clientParams("c1")
	if err := o.Put("dev", cp.Reverse()); err != nil {
		t.Fatal(err)
	}
	if c.Ctx, err = oscore.New(cp); err != nil {
		t.Fatal(err)
	}
	r, err = c.Register(h.ctx)
	oscoreCode(t, r, err, "2.01", true)
	cc := transportConn(t, h, "dev")
	if cc != first {
		t.Fatal("registered again on another connection")
	}
	reg, _ := h.srv.Store().ByEndpoint("dev")
	if !eventually(func() bool { return h.srv.Registered(reg.Peer()) }) {
		t.Fatal("registration not tracked")
	}
	cc.idleCheck(h)
	resp, err := h.srv.Read(h.ctx, "dev", p("/3/0/0"), server.ReadOptions{})
	mustResp(t, resp, err, "2.05")

	// Replaced contexts do not pile up on a connection that stays open.
	base := reg.Peer().(*oscorePeer).base.(*coapPeer)
	for range 20 {
		if err := o.Put("dev", clientParams("c1").Reverse()); err != nil {
			t.Fatal(err)
		}
		e, _ := o.Get("dev")
		o.peer(cc.cc, e)
	}
	if got := len(base.protected.l); got != 2 {
		t.Errorf("%d OSCORE peers on the connection, want 2: the registered and the current one", got)
	}
}
