package coap

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/security/oscore"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/testclient"
)

var rulesKey = []byte("0123456789abcdef")

// addCredential gives ep its first credential of a kind.
func addCredential(t *testing.T, h *harness, kind, ep string) {
	t.Helper()
	var err error
	switch kind {
	case "OSCORE":
		err = h.b.EnableOSCORE().Put(ep, clientParams(ep).Reverse())
	case "PSK":
		err = h.srv.Security().Put(server.SecurityInfo{Endpoint: ep, PSKIdentity: ep, PSKKey: rulesKey})
	case "X.509":
		err = h.srv.Security().Put(server.SecurityInfo{Endpoint: ep, X509: true})
	}
	if err != nil {
		t.Fatal(err)
	}
}

func sendBattery(ctx context.Context, c *testclient.Client) (*testclient.Response, error) {
	return c.Send(ctx, []lwm2m.Node{{Path: p("/3/0/9"), Value: lwm2m.Integer(50)}}, lwm2m.FormatSenMLJSON)
}

// notifyUnaccepted sends a notification that must not reach the application.
func notifyUnaccepted(t *testing.T, h *harness, c *testclient.Client) {
	t.Helper()
	req, _ := c.LastRequest()
	ctx, cancel := context.WithTimeout(h.ctx, 500*time.Millisecond)
	defer cancel()
	_, _ = c.Notify(ctx, req.Token)
	for {
		select {
		case e := <-h.ev.ch:
			if _, ok := e.(server.Notification); ok {
				t.Fatal("a notification without the credential was accepted")
			}
		default:
			return
		}
	}
}

// Once a device has a credential, nothing that it sends without is accepted,
// also if it registered before (#1080).
func TestPlainMessagesRefusedAfterFirstCredential(t *testing.T) {
	for _, kind := range []string{"OSCORE", "PSK", "X.509"} {
		for _, msg := range []string{"Register", "Update", "De-register", "Send", "Notify"} {
			t.Run(kind+"/"+msg, func(t *testing.T) {
				h := newHarness(t)
				h.b.EnableOSCORE()
				c := h.registered("pump")
				if msg == "Notify" {
					_, r, err := h.srv.Observe(h.ctx, "pump", p("/3/0/9"), server.ObserveOptions{})
					mustResp(t, r, err, "2.05")
				}
				before, _ := h.srv.Store().ByEndpoint("pump")
				addCredential(t, h, kind, "pump")
				var r *testclient.Response
				var err error
				want := "4.01"
				switch msg {
				case "Register":
					if r, err = c.Register(h.ctx); kind != "OSCORE" {
						want = "4.00" // SEC-07
					}
				case "Update":
					r, err = c.Update(h.ctx, nil, nil)
				case "De-register":
					r, err = c.Deregister(h.ctx)
				case "Send":
					r, err = sendBattery(h.ctx, c)
				case "Notify":
					notifyUnaccepted(t, h, c)
					return
				}
				mustCode(t, r, err, want)
				if after, ok := h.srv.Store().ByEndpoint("pump"); !ok || after.ID != before.ID || !after.LastUpdate.Equal(before.LastUpdate) {
					t.Fatal("the refused message changed the registration")
				}
			})
		}
	}
}

// With PSK or X.509 and OSCORE, a device must use both. Plain messages over its
// DTLS session are refused, whether or not they name the endpoint (#1084).
func TestDTLSAloneRefusedForDeviceWithOSCORE(t *testing.T) {
	for _, kind := range []string{"PSK", "X.509"} {
		t.Run(kind, func(t *testing.T) {
			s := newSecure(t)
			o := s.b.EnableOSCORE()
			opts := pskConfig("pump", rulesKey)
			if kind == "X.509" {
				opts = testclient.X509Config(s.x509Client("pump"), s.pki.pool, "lwm2m.test")
			} else {
				addCredential(t, s.harness, kind, "pump")
			}
			// Registered with DTLS only, before it gets OSCORE as well.
			c := s.mustRegisterSecure(testclient.Config{}, s.addr, opts)
			c.Set(p("/3/0/9"), lwm2m.Integer(100))
			_, r, err := s.srv.Observe(s.ctx, "pump", p("/3/0/9"), server.ObserveOptions{})
			mustResp(t, r, err, "2.05")
			cp := clientParams("pump")
			if err := o.Put("pump", cp.Reverse()); err != nil {
				t.Fatal(err)
			}
			notifyUnaccepted(t, s.harness, c)
			check := func(name string, r *testclient.Response, err error) {
				t.Helper()
				if err != nil || server.CodeString(r.Code) != "4.01" {
					t.Errorf("%s: %v %v, want 4.01", name, r, err)
				}
			}
			for _, q := range [][]string{{"lt=60", "lwm2m=1.1"}, {"ep=pump", "lt=60", "lwm2m=1.1"}} {
				r, err := c.RegisterRaw(s.ctx, q, []byte("</3/0>"), true)
				check("Register "+q[0], r, err)
			}
			ur, err := c.Update(s.ctx, nil, nil)
			check("Update", ur, err)
			sr, err := sendBattery(s.ctx, c)
			check("Send", sr, err)
			dr, err := c.Deregister(s.ctx)
			check("De-register", dr, err)

			s.srv.RemoveRegistration("pump")
			r2, err := c.RegisterRaw(s.ctx, []string{"lt=60", "lwm2m=1.1"}, []byte("</3/0>"), true)
			check("Register again", r2, err)
			if len(s.srv.Store().All()) != 0 {
				t.Error("a Register without OSCORE was stored")
			}
		})
	}
}

// A device that registered with DTLS and OSCORE cannot Send with DTLS alone.
func TestPlainSendRefusedOnProtectedRegistration(t *testing.T) {
	h := newHarness(t)
	o := h.b.EnableOSCORE()
	addCredential(t, h, "PSK", "pump")
	cp := clientParams("pump")
	if err := o.Put("pump", cp.Reverse()); err != nil {
		t.Fatal(err)
	}
	cfg := testclient.Config{Endpoint: "pump", PSKIdentity: "pump", PSKKey: rulesKey}
	r, err := h.oscoreDevice(cfg, cp).Register(h.ctx)
	oscoreCode(t, r, err, "2.01", true)
	sr, err := sendBattery(h.ctx, h.device(cfg))
	mustCode(t, sr, err, "4.01")
}

// pausedCommit stops the next Register when it is about to be stored.
type pausedCommit struct {
	server.Store
	armed   atomic.Bool
	entered chan struct{}
	resume  chan struct{}
}

func newPausedCommit() *pausedCommit {
	return &pausedCommit{Store: server.NewMemoryStore(), entered: make(chan struct{}), resume: make(chan struct{})}
}

func (s *pausedCommit) AddChecked(r *server.Registration) (*server.Registration, error) {
	if s.armed.CompareAndSwap(true, false) {
		close(s.entered)
		<-s.resume
	}
	return s.Add(r), nil
}

// A Register in progress is not stored for good when the credential changes
// before it is written, whatever the change and its own protection (#1079).
func TestRegisterInProgressWhenCredentialChanges(t *testing.T) {
	oscoreParams := clientParams("pump")
	putPSK := func(key string) func(*testing.T, *harness) {
		return func(t *testing.T, h *harness) {
			if err := h.srv.Security().Put(server.SecurityInfo{Endpoint: "pump", PSKIdentity: "pump", PSKKey: []byte(key)}); err != nil {
				t.Error(err)
			}
		}
	}
	putOSCORE := func(p oscore.Params) func(*testing.T, *harness) {
		return func(t *testing.T, h *harness) {
			if err := h.b.EnableOSCORE().Put("pump", p); err != nil {
				t.Error(err)
			}
		}
	}
	removeOSCORE := func(_ *testing.T, h *harness) { h.b.EnableOSCORE().Remove("pump") }
	removeSecurity := func(t *testing.T, h *harness) {
		if _, _, err := h.srv.Security().Remove("pump"); err != nil {
			t.Error(err)
		}
	}
	none := func(*testing.T, *harness) {}
	for _, tc := range []struct {
		name   string
		client string
		setup  []func(*testing.T, *harness)
		change func(*testing.T, *harness)
		want   string // "" when the session is closed
	}{
		{"OSCORE/unchanged", "OSCORE", []func(*testing.T, *harness){putOSCORE(oscoreParams.Reverse())}, none, "2.01"},
		{"OSCORE/deleted", "OSCORE", []func(*testing.T, *harness){putOSCORE(oscoreParams.Reverse())}, removeOSCORE, "4.01"},
		{"OSCORE/replaced", "OSCORE", []func(*testing.T, *harness){putOSCORE(oscoreParams.Reverse())}, putOSCORE(clientParams("pump").Reverse()), "4.01"},
		{"OSCORE/PSK added", "OSCORE", []func(*testing.T, *harness){putOSCORE(oscoreParams.Reverse())}, putPSK("0123456789abcdef"), "4.01"},
		{"NoSec/unchanged", "NoSec", nil, none, "2.01"},
		{"NoSec/OSCORE added", "NoSec", nil, putOSCORE(oscoreParams.Reverse()), "4.01"},
		{"NoSec/PSK added", "NoSec", nil, putPSK("0123456789abcdef"), "4.01"},
		{"PSK/OSCORE added", "PSK", []func(*testing.T, *harness){putPSK("0123456789abcdef")}, putOSCORE(oscoreParams.Reverse()), "4.01"},
		{"PSK/deleted", "PSK", []func(*testing.T, *harness){putPSK("0123456789abcdef")}, removeSecurity, ""},
		{"X.509/deleted", "X.509", nil, removeSecurity, "4.01"},
		{"PSK and OSCORE/PSK replaced", "both", []func(*testing.T, *harness){putPSK("0123456789abcdef"), putOSCORE(oscoreParams.Reverse())}, putPSK("fedcba9876543210"), ""},
		{"PSK and OSCORE/OSCORE deleted", "both", []func(*testing.T, *harness){putPSK("0123456789abcdef"), putOSCORE(oscoreParams.Reverse())}, removeOSCORE, "4.01"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := newPausedCommit()
			h := newHarness(t, func(c *server.Config) { c.Store = store })
			h.b.EnableOSCORE()
			for _, f := range tc.setup {
				f(t, h)
			}
			done := make(chan struct{}, 8)
			h.b.afterHook = func() { done <- struct{}{} }
			ctx, cancel := context.WithTimeout(h.ctx, 5*time.Second)
			defer cancel()
			var register func() (*testclient.Response, error)
			switch tc.client {
			case "NoSec":
				c := h.device(testclient.Config{Endpoint: "pump"})
				register = func() (*testclient.Response, error) { return c.Register(ctx) }
			case "PSK":
				c := h.device(testclient.Config{Endpoint: "pump", PSKIdentity: "pump", PSKKey: rulesKey})
				register = func() (*testclient.Response, error) { return c.Register(ctx) }
			case "X.509":
				s := &secureSetup{harness: h, pki: newDTLSPKI(t)}
				addr := h.listenSecure(certModes(t, s.pki))
				c, err := h.secureDevice(testclient.Config{Endpoint: "pump"}, addr, testclient.X509Config(s.x509Client("pump"), s.pki.pool, "lwm2m.test"))
				if err != nil {
					t.Fatal(err)
				}
				register = func() (*testclient.Response, error) { return c.Register(ctx) }
			default:
				cfg := testclient.Config{Endpoint: "pump"}
				if tc.client == "both" {
					cfg.PSKIdentity, cfg.PSKKey = "pump", rulesKey
				}
				c := h.oscoreDevice(cfg, oscoreParams)
				register = func() (*testclient.Response, error) {
					r, err := c.Register(ctx)
					if err != nil {
						return nil, err
					}
					return &r.Response, nil
				}
			}
			store.armed.Store(true)
			type result struct {
				r   *testclient.Response
				err error
			}
			results := make(chan result, 1)
			go func() { r, err := register(); results <- result{r, err} }()
			select {
			case <-store.entered:
			case <-ctx.Done():
				t.Fatal("the Register was not stored")
			}
			for len(done) > 0 { // of the request that got the Echo
				<-done
			}
			// A PSK change waits for the Register after its commit, see Guard.
			changed := make(chan struct{})
			go func() { defer close(changed); tc.change(t, h) }()
			select {
			case <-changed:
			case <-time.After(200 * time.Millisecond):
			}
			close(store.resume)
			defer func() { <-changed }()
			if tc.want != "" {
				got := <-results
				mustCode(t, got.r, got.err, tc.want)
			}
			select {
			case <-done:
			case <-ctx.Done():
				t.Fatal("the Register did not finish")
			}
			if _, ok := h.srv.Store().ByEndpoint("pump"); ok != (tc.want == "2.01") {
				t.Fatalf("registered = %v after %q", ok, tc.want)
			}
			h.ev.mu.Lock()
			defer h.ev.mu.Unlock()
			for _, e := range h.ev.l {
				if _, ok := e.(server.Registered); ok && tc.want != "2.01" {
					t.Error("the refused Register emitted an event")
				}
			}
		})
	}
}

// A refused Register that had replaced a registration ends that one too, and
// says so: the store no longer has it.
func TestRefusedRegisterEndsReplacedRegistration(t *testing.T) {
	store := newPausedCommit()
	h := newHarness(t, func(c *server.Config) { c.Store = store })
	c := h.registered("pump")
	old, _ := h.srv.Store().ByEndpoint("pump")
	store.armed.Store(true)
	type result struct {
		r   *testclient.Response
		err error
	}
	results := make(chan result, 1)
	go func() { r, err := c.Register(h.ctx); results <- result{r, err} }()
	select {
	case <-store.entered:
	case <-h.ctx.Done():
		t.Fatal("the Register was not stored")
	}
	addCredential(t, h, "PSK", "pump")
	close(store.resume)
	got := <-results
	mustCode(t, got.r, got.err, "4.01")
	if _, ok := h.srv.Store().ByEndpoint("pump"); ok {
		t.Error("a registration is left")
	}
	for {
		select {
		case e := <-h.ev.ch:
			if d, ok := e.(server.Deregistered); ok {
				if d.Registration.ID != old.ID || d.Reason != server.ReasonRemoved {
					t.Errorf("Deregistered: %+v", d)
				}
				return
			}
		case <-time.After(2 * time.Second):
			t.Fatal("no Deregistered event for the replaced registration")
		}
	}
}

// Messages are refused with 5.03, not accepted, when it is not known whether
// the device has a credential or whether its credential is still valid.
func TestMessagesRefusedWhenCredentialUnknown(t *testing.T) {
	for _, protected := range []bool{false, true} {
		name := map[bool]string{false: "plain", true: "protected"}[protected]
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			o := h.b.EnableOSCORE()
			cp := clientParams("pump")
			var down atomic.Bool
			fail := errors.New("database down")
			o.Lookup = func([]byte, string) (string, oscore.Params, bool, error) {
				if down.Load() {
					return "", oscore.Params{}, false, fail
				}
				return "pump", cp.Reverse(), protected, nil
			}
			o.CredentialSnapshot = func(string) (oscore.Params, [16]byte, bool, error) {
				if down.Load() {
					return oscore.Params{}, [16]byte{}, false, fail
				}
				return cp.Reverse(), [16]byte{1}, true, nil
			}
			var c *testclient.Client
			update := func() (*testclient.Response, error) { return c.Update(h.ctx, nil, nil) }
			if protected {
				oc := h.oscoreDevice(testclient.Config{Endpoint: "pump"}, cp)
				c = oc.Client
				r, err := oc.Register(h.ctx)
				oscoreCode(t, r, err, "2.01", true)
				oc.SetLocation(r.Location[1])
				update = func() (*testclient.Response, error) {
					r, err := oc.Update(h.ctx, nil)
					if err != nil {
						return nil, err
					}
					return &r.Response, nil
				}
			} else {
				c = h.registered("pump")
			}
			down.Store(true)
			r, err := update()
			mustCode(t, r, err, "5.03")
			if !protected {
				r, err = sendBattery(h.ctx, c)
				mustCode(t, r, err, "5.03")
			}
			down.Store(false)
			r, err = update()
			mustCode(t, r, err, "2.04")
		})
	}
}

// A notification is not acknowledged when its credential cannot be checked, so
// the device sends it again.
func TestNotificationNotAcknowledgedWhenCredentialUnknown(t *testing.T) {
	h := newHarness(t)
	o := h.b.EnableOSCORE()
	var down atomic.Bool
	o.Lookup = func([]byte, string) (string, oscore.Params, bool, error) {
		if down.Load() {
			return "", oscore.Params{}, false, errors.New("database down")
		}
		return "", oscore.Params{}, false, nil
	}
	c := h.registered("pump")
	_, r, err := h.srv.Observe(h.ctx, "pump", p("/3/0/9"), server.ObserveOptions{})
	mustResp(t, r, err, "2.05")
	req, _ := c.LastRequest()
	down.Store(true)
	ctx, cancel := context.WithTimeout(h.ctx, 500*time.Millisecond)
	defer cancel()
	if res, err := c.Notify(ctx, req.Token); err == nil {
		t.Fatalf("answered with %v, want no answer", res)
	}
	down.Store(false)
	if res, err := c.Notify(h.ctx, req.Token); err != nil || res != testclient.NotifyAcked {
		t.Fatalf("after the outage: %v %v, want an ACK", res, err)
	}
}

// Messages that were received before their DTLS session was closed are refused.
func TestPeerOfRevokedPSKHasNoCredential(t *testing.T) {
	h := newHarness(t)
	addCredential(t, h, "PSK", "pump")
	h.mustRegisterSecure(testclient.Config{Endpoint: "pump"}, h.dtls, pskConfig("pump", rulesKey))
	var peer *coapPeer
	h.b.peers.Range(func(_, v any) bool { peer = v.(*coapPeer); return false })
	if err := peer.CheckCredential("pump"); err != nil {
		t.Fatal(err)
	}
	h.b.RevokePSKIdentity("pump")
	if err := peer.CheckCredential("pump"); !errors.Is(err, server.ErrPeerRevoked) {
		t.Fatalf("revoked session: %v", err)
	}
}

// An OSCORE context is the credential of its own endpoint only. An outdated
// one stays, and so keeps refusing plain messages, if no Lookup can replace it.
func TestOSCOREPeerCredential(t *testing.T) {
	h := newHarness(t)
	o := h.b.EnableOSCORE()
	params := clientParams("pump").Reverse()
	gen := [16]byte{1}
	o.CredentialSnapshot = func(string) (oscore.Params, [16]byte, bool, error) { return params, gen, true, nil }
	if err := o.Put("pump", params); err != nil {
		t.Fatal(err)
	}
	e, _ := o.Get("pump")
	peer := &oscorePeer{base: &coapPeer{}, o: o, e: e}
	if err := peer.CheckCredential("pump"); err != nil {
		t.Fatal(err)
	}
	if err := peer.CheckCredential("other"); !errors.Is(err, server.ErrPeerRevoked) {
		t.Errorf("context of another endpoint: %v", err)
	}
	gen = [16]byte{2}
	if err := peer.CheckCredential("pump"); !errors.Is(err, server.ErrPeerRevoked) {
		t.Errorf("outdated context: %v", err)
	}
	if err := o.CheckPlain("pump"); !errors.Is(err, server.ErrPeerRevoked) {
		t.Errorf("plain message after that: %v", err)
	}
}

// A protected message is checked against the stored credential, so an old key
// stops working when its replacement is committed, before the context is
// removed. The first refusal drops that context, and the next message loads the
// stored one.
func TestProtectedMessageNeedsStoredCredential(t *testing.T) {
	type state struct {
		p   oscore.Params
		gen [16]byte
		ok  bool
	}
	cp := clientParams("pump")
	for _, tc := range []struct {
		name string
		next state
		want string
	}{
		{"deleted", state{}, "4.01"},
		{"replaced", state{clientParams("pump").Reverse(), [16]byte{2}, true}, "4.00"},
		{"same key, new generation", state{cp.Reverse(), [16]byte{2}, true}, "2.04"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			o := h.b.EnableOSCORE()
			var now atomic.Pointer[state]
			now.Store(&state{cp.Reverse(), [16]byte{1}, true})
			o.Lookup = func([]byte, string) (string, oscore.Params, bool, error) {
				s := now.Load()
				return "pump", s.p, s.ok, nil
			}
			o.CredentialSnapshot = func(string) (oscore.Params, [16]byte, bool, error) {
				s := now.Load()
				return s.p, s.gen, s.ok, nil
			}
			c := h.oscoreDevice(testclient.Config{Endpoint: "pump"}, cp)
			r, err := c.Register(h.ctx)
			oscoreCode(t, r, err, "2.01", true)
			c.SetLocation(r.Location[1])
			now.Store(&tc.next)
			r, err = c.Update(h.ctx, nil)
			oscoreCode(t, r, err, "4.01", true)
			r, err = c.Update(h.ctx, nil)
			if err == nil && len(r.Echo) > 0 { // the context is new to the server
				r, err = c.Raw(h.ctx, 2, "/rd/"+c.Location(), nil, nil, nil, echoOpt(r.Echo))
			}
			if err != nil || server.CodeString(r.Code) != tc.want {
				t.Fatalf("Update: %+v %v, want %s", r, err, tc.want)
			}
		})
	}
}
