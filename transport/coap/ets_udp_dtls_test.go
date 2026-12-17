package coap

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/testclient"
	piondtls "github.com/pion/dtls/v4"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

// TestETSCertificateServerIdentityFailure simulates ETS 1.1-int-403, not hardware.
func TestETSCertificateServerIdentityFailure(t *testing.T) {
	for _, tc := range []struct {
		name       string
		serverName string
		wantFail   bool
	}{
		{"matching", "server.example.com", false},
		{"mismatched", "server-fail.example.com", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			pki := newDTLSPKI(t)
			cert := pki.issue(t, "server.example.com", "server.example.com")
			leaf, err := x509.ParseCertificate(cert.Certificate[0])
			if err != nil {
				t.Fatal(err)
			}
			if len(leaf.DNSNames) != 1 || leaf.DNSNames[0] != "server.example.com" {
				t.Fatalf("server leaf DNS SANs = %v", leaf.DNSNames)
			}
			addr := h.listenSecure(CertificateModes{Certificates: []tls.Certificate{cert}, ClientCAs: pki.pool})
			const ep = "ets-403"
			if err := h.srv.Security().Put(server.SecurityInfo{Endpoint: ep, X509: true}); err != nil {
				t.Fatal(err)
			}
			clientCert := pki.issue(t, ep)
			opts := testclient.X509Config(clientCert, pki.pool, tc.serverName)
			peer, err := net.ResolveUDPAddr("udp", addr)
			if err != nil {
				t.Fatal(err)
			}
			conn, err := piondtls.Dial("udp", peer, opts...)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			ctx, cancel := context.WithTimeout(h.ctx, 5*time.Second)
			defer cancel()
			err = conn.HandshakeContext(ctx)
			if tc.wantFail {
				var hostnameErr x509.HostnameError
				if !errors.As(err, &hostnameErr) {
					t.Fatalf("handshake error = %v, want hostname verification error", err)
				}
				if _, ok := h.srv.Store().ByEndpoint(ep); ok {
					t.Fatal("server recorded a registration after failed handshake")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			c, err := h.secureDevice(testclient.Config{Endpoint: ep, Version: "1.1", Binding: "U"}, addr, opts)
			if err != nil {
				t.Fatal(err)
			}
			r, err := c.Register(h.ctx)
			mustCode(t, r, err, "2.01")
			if _, ok := h.srv.Store().ByEndpoint(ep); !ok {
				t.Fatal("server did not record registration")
			}
		})
	}
}

// TestETSUDPDTLSCertificate simulates ETS 1.1-int-402, not physical hardware.
func TestETSUDPDTLSCertificate(t *testing.T) {
	s := newSecure(t)
	const ep = "ets-402"
	cert := s.x509Client(ep)

	// A trusted certificate with an unprovisioned identity must not register.
	badEP := "ets-402-unprovisioned"
	bad := s.pki.issue(t, badEP)
	s.handshakeFails(testclient.Config{Endpoint: badEP}, s.addr, testclient.X509Config(bad, s.pki.pool, "lwm2m.test"))
	if _, ok := s.srv.Store().ByEndpoint(badEP); ok {
		t.Fatal("unprovisioned client registered")
	}

	c, err := s.secureDevice(testclient.Config{Endpoint: ep, Version: "1.1", Binding: "U"}, s.addr, testclient.X509Config(cert, s.pki.pool, "lwm2m.test"))
	if err != nil {
		t.Fatal(err)
	}
	r, err := c.Register(s.ctx)
	mustCode(t, r, err, "2.01")
	if len(r.Location) != 2 || r.Location[0] != "rd" || r.Location[1] == "" {
		t.Fatalf("registration location = %v", r.Location)
	}
	reg, ok := s.srv.Store().ByEndpoint(ep)
	if !ok || reg.ID != r.Location[1] || reg.Identity.Mode != server.ModeX509 || reg.Identity.CertCN != ep || reg.Peer() == nil || reg.Peer().Binding() != "U" {
		t.Fatalf("registration = %+v", reg)
	}
	format := lwm2m.FormatTLV
	resp, err := s.srv.Read(s.ctx, ep, p("/3/0"), server.ReadOptions{Accept: &format})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Code != codes.Content || !resp.HasFormat || resp.ContentFormat != format || resp.DecodeErr != nil {
		t.Fatalf("read = %+v", resp)
	}
	req, ok := c.LastRequest()
	if !ok || req.Code != codes.GET || req.Path != "/3/0" || req.Accept == nil || *req.Accept != format {
		t.Fatalf("read request = %+v", req)
	}
	want := []lwm2m.Node{
		lwm2m.ValueNode(p("/3/0/0"), lwm2m.String("Open Mobile Alliance")),
		lwm2m.ValueNode(p("/3/0/1"), lwm2m.String("Lightweight M2M Client")),
	}
	if !lwm2m.NodesEqual(resp.Nodes, want) {
		t.Fatalf("decoded nodes = %v, want %v", resp.Nodes, want)
	}
}
