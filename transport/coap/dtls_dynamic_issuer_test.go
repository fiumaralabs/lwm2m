package coap

import (
	"crypto/tls"
	"crypto/x509"
	"sync/atomic"
	"testing"

	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/testclient"
)

func TestDynamicClientIssuer(t *testing.T) {
	h := newHarness(t)
	serverPKI := newDTLSPKI(t)
	first := newDTLSPKI(t)
	second := newDTLSPKI(t)
	var current atomic.Pointer[x509.CertPool]
	current.Store(first.pool)
	if err := h.srv.Security().Put(server.SecurityInfo{Endpoint: "pump", X509: true}); err != nil {
		t.Fatal(err)
	}
	cert1 := first.issue(t, "pump")
	cert2 := second.issue(t, "pump")
	other := first.issue(t, "other")
	addr := h.listenSecure(CertificateModes{Certificates: []tls.Certificate{serverPKI.issue(t, "lwm2m.test", "lwm2m.test")}, DynamicClientCAs: func(endpoint string) *x509.CertPool {
		if endpoint != "pump" {
			return nil
		}
		return current.Load()
	}})
	psk := []byte("0123456789abcdef")
	if err := h.srv.Security().Put(server.SecurityInfo{Endpoint: "psk", PSKIdentity: "psk-id", PSKKey: psk}); err != nil {
		t.Fatal(err)
	}
	h.mustRegisterSecure(testclient.Config{Endpoint: "psk"}, addr, testclient.PSKConfig("psk-id", psk))
	h.mustRegisterSecure(testclient.Config{Endpoint: "pump"}, addr, testclient.X509Config(cert1, serverPKI.pool, "lwm2m.test"))
	h.handshakeFails(testclient.Config{Endpoint: "pump"}, addr, testclient.X509Config(cert2, serverPKI.pool, "lwm2m.test"))
	h.handshakeFails(testclient.Config{Endpoint: "pump"}, addr, testclient.X509Config(other, serverPKI.pool, "lwm2m.test"))
	current.Store(second.pool)
	h.handshakeFails(testclient.Config{Endpoint: "pump"}, addr, testclient.X509Config(cert1, serverPKI.pool, "lwm2m.test"))
	h.mustRegisterSecure(testclient.Config{Endpoint: "pump"}, addr, testclient.X509Config(cert2, serverPKI.pool, "lwm2m.test"))
}
