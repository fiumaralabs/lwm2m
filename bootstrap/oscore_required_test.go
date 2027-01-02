package bootstrap

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/security/oscore"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

// countingPeer answers like a cooperative client and counts what it gets.
func countingPeer(id server.Identity) *fakePeer {
	return &fakePeer{id: id, fn: func(_ context.Context, _ int, m *server.Message) (*server.Message, error) { return answer(m), nil }}
}

func (f *fakePeer) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.n
}

// Every way into the Bootstrap-Server refuses an unprotected peer for a device
// with an OSCORE context, also one that (D)TLS authenticated, with or without
// ep (#1083). HandleUplink is what the MQTT binding calls.
func TestUnprotectedPeerRefusedForOSCOREContext(t *testing.T) {
	h := newHarness(t)
	for _, ep := range []string{"nosec", "psk"} {
		if err := h.bs.EnableOSCORE().Put(ep, clientOSCORE(ep).Reverse()); err != nil {
			t.Fatal(err)
		}
		h.put(ep, c1("coaps://dm.example.com", ep, "dm-key-0123456789"))
	}
	h.put("free", c1("coaps://dm.example.com", "free", "dm-key-0123456789"))
	if err := h.sec.Put(server.SecurityInfo{Endpoint: "psk", PSKIdentity: "psk-id", PSKKey: []byte("0123456789abcdef")}); err != nil {
		t.Fatal(err)
	}
	psk := server.Identity{Mode: server.ModePSK, PSKIdentity: "psk-id"}
	for _, tc := range []struct {
		name  string
		id    server.Identity
		ep    string
		query []string
	}{
		{"NoSec", nosec(), "nosec", []string{"ep=nosec"}},
		{"PSK", psk, "psk", []string{"ep=psk"}},
		{"PSK without ep", psk, "psk", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			peer := countingPeer(tc.id)
			for _, m := range []*server.Message{{Code: codes.POST, Path: "/bs", Query: tc.query}, {Code: codes.GET, Path: "/bspack", Query: tc.query}} {
				r, after := h.bs.HandleUplink(peer, m)
				after()
				if r.Code != codes.Unauthorized || len(r.Payload) != 0 {
					t.Errorf("%s: %v with %d bytes, want 4.01 and no payload", m.Path, r.Code, len(r.Payload))
				}
			}
			if err := h.bs.StartServerInitiated(peer, tc.ep); err == nil {
				t.Error("StartServerInitiated accepted the peer")
			}
			select {
			case r := <-h.results:
				t.Errorf("a session ran: %+v", r)
			case <-time.After(100 * time.Millisecond):
			}
			if n := peer.count(); n != 0 {
				t.Errorf("%d requests sent to the peer", n)
			}
		})
	}
	if r, _ := h.bs.HandleUplink(countingPeer(nosec()), &server.Message{Code: codes.GET, Path: "/bspack", Query: []string{"ep=free"}}); r.Code != codes.Content {
		t.Errorf("Pack-Request without a context: %v, want 2.05", r.Code)
	}
}

// A device with a PSK and an OSCORE context is served when it uses both: its
// identity is then that of the DTLS session.
func TestOSCOREOverDTLSBootstrapIsServed(t *testing.T) {
	h := newHarness(t)
	key := []byte("0123456789abcdef")
	if err := h.sec.Put(server.SecurityInfo{Endpoint: "both", PSKIdentity: "both", PSKKey: key}); err != nil {
		t.Fatal(err)
	}
	cp := clientOSCORE("both")
	if err := h.bs.EnableOSCORE().Put("both", cp.Reverse()); err != nil {
		t.Fatal(err)
	}
	h.put("both", c1("coaps://dm.example.com", "both", "dm-key-0123456789"))
	b := testclient.NewBootstrap(testclient.Config{Endpoint: "both", PSKIdentity: "both", PSKKey: key})
	ctx, err := oscore.New(cp)
	if err != nil {
		t.Fatal(err)
	}
	c := testclient.NewOSCOREOn(b.Client, ctx)
	if err := c.Dial(h.dtls); err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	r, err := c.Do(h.ctx, codes.GET, "/bspack", []string{"ep=both"}, nil, nil)
	if err != nil || r.Code != codes.Content || !r.Protected {
		t.Fatalf("Pack-Request over DTLS and OSCORE: %+v %v, want 2.05", r, err)
	}
}

// failingPSKLookup cannot look up PSK identities.
type failingPSKLookup struct{ server.SecurityStore }

func (failingPSKLookup) ByPSKIdentity(string) (server.SecurityInfo, bool) {
	return server.SecurityInfo{}, false
}
func (s failingPSKLookup) ByEndpointChecked(ep string) (server.SecurityInfo, bool, error) {
	si, ok := s.ByEndpoint(ep)
	return si, ok, nil
}
func (failingPSKLookup) ByPSKIdentityChecked(string) (server.SecurityInfo, bool, error) {
	return server.SecurityInfo{}, false, server.ErrRegistrationUnavailable
}

// Without ep the PSK identity names the endpoint; when it cannot be looked up
// the answer is 5.00, so the client can tell it from a refusal (#1082).
func TestBootstrapWithoutEndpointWhenPSKLookupFails(t *testing.T) {
	h := newHarness(t, func(c *Config) { c.Security = failingPSKLookup{c.Security} })
	peer := countingPeer(server.Identity{Mode: server.ModePSK, PSKIdentity: "id"})
	for _, m := range []*server.Message{{Code: codes.POST, Path: "/bs"}, {Code: codes.GET, Path: "/bspack"}} {
		if r, _ := h.bs.HandleUplink(peer, m); r.Code != codes.InternalServerError {
			t.Errorf("%s: %v, want 5.00", m.Path, r.Code)
		}
	}
}

// Put cannot check that the Master Secret is not the device's PSK when the
// lookup fails, so it fails (#1082).
func TestPutFailsWhenCredentialLookupFails(t *testing.T) {
	h := newHarness(t, func(c *Config) { c.Security = unreadableSecurity{c.Security} })
	o := h.bs.EnableOSCORE()
	if err := o.Put("ep1", clientOSCORE("c1").Reverse()); !errors.Is(err, server.ErrRegistrationUnavailable) {
		t.Errorf("Put = %v, want the lookup failure", err)
	}
	if o.Bound("ep1") {
		t.Error("the context was stored")
	}
}
