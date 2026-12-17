package bootstrap

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/security/est"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/fiumaralabs/lwm2m/transport/coap"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

// TestETSClientInitiatedBootstrapEST simulates the int-10 exchange, including
// the ETS mode-2 and empty-credential values. An additional /0/1/0 URI
// makes the otherwise mixed-instance server account usable for registration.
func TestETSClientInitiatedBootstrapEST(t *testing.T) {
	const ep = "ets-int-10"
	h := newHarness(t)
	ca, err := est.NewTestCA("int-10 CA")
	if err != nil {
		t.Fatal(err)
	}
	if err = h.bs.MountEST(&est.Server{CA: ca}); err != nil {
		t.Fatal(err)
	}
	if err = h.sec.Put(server.SecurityInfo{Endpoint: ep, PSKIdentity: ep, PSKKey: []byte(bsKey)}); err != nil {
		t.Fatal(err)
	}
	serverKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	csr, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{Subject: pkix.Name{CommonName: "localhost"}, DNSNames: []string{"localhost"}}, serverKey)
	if err != nil {
		t.Fatal(err)
	}
	request, err := x509.ParseCertificateRequest(csr)
	if err != nil {
		t.Fatal(err)
	}
	serverCert, err := ca.Issue(request)
	if err != nil {
		t.Fatal(err)
	}
	dm := server.New(server.Config{RequestTimeout: 5 * time.Second})
	t.Cleanup(func() { _ = dm.Close() })
	binding := coap.New(dm)
	t.Cleanup(func() { _ = binding.Close() })
	pool := x509.NewCertPool()
	pool.AddCert(ca.Cert)
	dc, err := binding.DTLSConfig(coap.CertificateModes{Certificates: []tls.Certificate{{Certificate: [][]byte{serverCert.Raw}, PrivateKey: serverKey}}, ClientCAs: pool})
	if err != nil {
		t.Fatal(err)
	}
	addr, err := binding.ListenDTLS("127.0.0.1:0", dc)
	if err != nil {
		t.Fatal(err)
	}
	if err = dm.Security().Put(server.SecurityInfo{Endpoint: ep, X509: true}); err != nil {
		t.Fatal(err)
	}
	uri := "coaps://" + addr.String()
	values := map[string]lwm2m.Value{
		"/0/0/0": lwm2m.String(uri), "/0/1/0": lwm2m.String(uri), "/0/1/1": lwm2m.Boolean(false),
		"/0/1/2": lwm2m.Integer(2), "/0/1/3": lwm2m.Opaque([]byte{}),
		"/0/1/4": lwm2m.Opaque(serverCert.Raw), "/0/1/5": lwm2m.Opaque([]byte{}),
		"/0/1/10": lwm2m.Integer(1),
	}
	var nodes []lwm2m.Node
	for path, value := range values {
		nodes = append(nodes, lwm2m.ValueNode(p(path), value))
	}
	srv := ServerConfig{ShortID: 1, Lifetime: 86400, Binding: "U"}
	h.put(ep, &BootstrapConfig{Writes: []Write{{Path: p("/0"), Nodes: nodes}, {Path: p("/1/1"), Nodes: srv.nodes(p("/1/1"))}}})
	c := h.client(ep, testclient.Config{Version: "1.1", PSKIdentity: ep, PSKKey: []byte(bsKey)})
	// The test client starts with no Server object instance.
	if _, ok := c.Get(p("/1/1/0")); ok {
		t.Fatal("server account already exists")
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	csr, err = x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{Subject: pkix.Name{CommonName: ep}}, key)
	if err != nil {
		t.Fatal(err)
	}
	format := lwm2m.ContentFormat(est.FormatPKCS10)
	r, err := c.Raw(h.ctx, codes.POST, est.Root+"/sen", nil, &format, csr)
	mustCode(t, r, err, codes.Changed)
	certs, err := est.ParseCertsOnly(r.Body)
	if err != nil || len(certs) != 1 {
		t.Fatalf("enrollment certificates: %v %d", err, len(certs))
	}
	issuedKey, ok := certs[0].PublicKey.(*ecdsa.PublicKey)
	if !ok || certs[0].Subject.CommonName != ep || !issuedKey.Equal(&key.PublicKey) {
		t.Fatal("issued certificate does not match endpoint and key")
	}
	if _, err = certs[0].Verify(x509.VerifyOptions{Roots: pool, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}); err != nil {
		t.Fatalf("issued certificate: %v", err)
	}
	fin, result := h.bootstrap(c, c.BootstrapQuery(nil))
	if fin != codes.Changed || result.Err != nil || result.Endpoint != ep {
		t.Fatalf("finish %v, result %+v", fin, result)
	}
	if got := methods(c.Requests()); got != "PUT /0, PUT /1/1, POST /bs" {
		t.Fatalf("requests: %s", got)
	}
	if len(result.Steps) != 3 {
		t.Fatalf("steps: %+v", result.Steps)
	}
	for _, step := range result.Steps {
		if step.Result != codes.Changed {
			t.Fatalf("step: %+v", step)
		}
	}
	for path, want := range values {
		if got, ok := c.Get(p(path)); !ok || !got.Equal(want) {
			t.Fatalf("%s = %v present %v, want %v", path, got, ok, want)
		}
	}
	for path, want := range map[string]lwm2m.Value{"/1/1/0": lwm2m.Integer(1), "/1/1/1": lwm2m.Integer(86400), "/1/1/7": lwm2m.String("U")} {
		if got, ok := c.Get(p(path)); !ok || !got.Equal(want) {
			t.Fatalf("%s = %v present %v", path, got, ok)
		}
	}
	if err = c.Close(); err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(serverCert)
	roots.AddCert(ca.Cert)
	if err = c.DialDTLS(addr.String(), testclient.X509Config(tls.Certificate{Certificate: [][]byte{certs[0].Raw}, PrivateKey: key}, roots, "localhost")...); err != nil {
		t.Fatal(err)
	}
	r, err = c.Register(h.ctx)
	mustCode(t, r, err, codes.Created)
	reg, ok := dm.Store().ByEndpoint(ep)
	if !ok || reg.Identity.Mode != server.ModeX509 || reg.Identity.CertCN != ep {
		t.Fatalf("registration %+v", reg)
	}
}
