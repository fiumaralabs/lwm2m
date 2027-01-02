package bootstrap

import (
	"crypto/tls"
	"sync/atomic"
	"testing"

	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/fiumaralabs/lwm2m/transport/coap"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

// A device with a (D)TLS credential and OSCORE must use both, also when it
// leaves out ep because its DTLS identity names it (#1084).
func TestBootstrapOverDTLSAloneRefusedForDeviceWithOSCORE(t *testing.T) {
	for _, kind := range []string{"PSK", "X.509"} {
		t.Run(kind, func(t *testing.T) {
			h := newHarness(t)
			h.put("ep1", c1("coaps://s.example.com", "ep1", "dm-key-0123456789"))
			var c *testclient.BootstrapClient
			if kind == "PSK" {
				key := []byte("0123456789abcdef")
				if err := h.sec.Put(server.SecurityInfo{Endpoint: "ep1", PSKIdentity: "id1", PSKKey: key}); err != nil {
					t.Fatal(err)
				}
				c = h.client("ep1", testclient.Config{PSKIdentity: "id1", PSKKey: key})
			} else {
				k := newPKI(t)
				addr := h.certListener(t, coap.CertificateModes{Certificates: []tls.Certificate{k.leaf(t, "bs")}, ClientCAs: k.pool})
				if err := h.sec.Put(server.SecurityInfo{Endpoint: "ep1", X509: true}); err != nil {
					t.Fatal(err)
				}
				c = testclient.NewBootstrap(testclient.Config{Endpoint: "ep1"})
				c13(c, ModeX509, "", "")
				if err := c.DialDTLS(addr, testclient.X509Config(k.leaf(t, "ep1"), k.pool, "127.0.0.1")...); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = c.Close() })
			}
			if err := h.bs.EnableOSCORE().Put("ep1", clientOSCORE("dev1").Reverse()); err != nil {
				t.Fatal(err)
			}
			for name, query := range map[string][]string{"without ep": nil, "empty ep": {"ep="}, "with ep": {"ep=ep1"}} {
				if r, err := c.PackRequest(h.ctx, query, nil); err != nil || r.Code != codes.Unauthorized {
					t.Errorf("Pack-Request %s: %+v %v, want 4.01", name, r, err)
				}
				if r, err := c.BootstrapRequest(h.ctx, query); err != nil || r.Code != codes.Unauthorized {
					t.Errorf("Bootstrap-Request %s: %+v %v, want 4.01", name, r, err)
				}
			}
		})
	}
}

// Without ep, a failed identity lookup cannot tell whether OSCORE is needed.
func TestBootstrapWithoutEpRefusedWhenIdentityLookupFails(t *testing.T) {
	var failing *failingIdentity
	h := newHarness(t, func(c *Config) {
		failing = &failingIdentity{SecurityStore: c.Security}
		c.Security = failing
	})
	h.put("ep1", c1("coaps://s.example.com", "ep1", "dm-key-0123456789"))
	key := []byte("0123456789abcdef")
	if err := h.sec.Put(server.SecurityInfo{Endpoint: "ep1", PSKIdentity: "id1", PSKKey: key}); err != nil {
		t.Fatal(err)
	}
	h.bs.EnableOSCORE()
	c := h.client("ep1", testclient.Config{PSKIdentity: "id1", PSKKey: key})
	r, err := c.BootstrapRequest(h.ctx, nil)
	mustCode(t, r, err, codes.InternalServerError)
}

// failingIdentity serves the handshake but fails the first checked identity
// lookup. A later one succeeds, so the first failure alone must refuse.
type failingIdentity struct {
	server.SecurityStore
	failed atomic.Bool
}

func (s *failingIdentity) ByEndpointChecked(ep string) (server.SecurityInfo, bool, error) {
	si, ok := s.ByEndpoint(ep)
	return si, ok, nil
}

func (s *failingIdentity) ByPSKIdentityChecked(id string) (server.SecurityInfo, bool, error) {
	if s.failed.CompareAndSwap(false, true) {
		return server.SecurityInfo{}, false, server.ErrRegistrationUnavailable
	}
	si, ok := s.ByPSKIdentity(id)
	return si, ok, nil
}
