package bootstrap

import (
	"crypto/tls"
	"crypto/x509"
	"slices"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/fiumaralabs/lwm2m/transport/coap"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

// TestETSBootstrapFullCertificate simulates ETS 1.1-int-2 over UDP DTLS.
func TestETSBootstrapFullCertificate(t *testing.T) {
	h := newHarness(t)
	k := newPKI(t)
	const ep = "ets-int-2"
	bsCert, dmCert, clientCert := k.leaf(t, "bs"), k.leaf(t, "server"), k.leaf(t, ep)
	bsAddr := h.certListener(t, coap.CertificateModes{Certificates: []tls.Certificate{bsCert}, ClientCAs: k.pool})
	dm := server.New(server.Config{RequestTimeout: 5 * time.Second})
	t.Cleanup(func() { _ = dm.Close() })
	binding := coap.New(dm)
	t.Cleanup(func() { _ = binding.Close() })
	dtlsConfig, err := binding.DTLSConfig(coap.CertificateModes{Certificates: []tls.Certificate{dmCert}, ClientCAs: k.pool})
	if err != nil {
		t.Fatal(err)
	}
	dmAddr, err := binding.ListenDTLS("127.0.0.1:0", dtlsConfig)
	if err != nil {
		t.Fatal(err)
	}
	for _, store := range []server.SecurityStore{h.sec, dm.Security()} {
		if err := store.Put(server.SecurityInfo{Endpoint: ep, X509: true}); err != nil {
			t.Fatal(err)
		}
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(clientCert.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	uri := "coaps://" + dmAddr.String()
	h.put(ep, &BootstrapConfig{
		Security: map[uint16]SecurityConfig{0: {URI: uri, SecurityMode: ModeX509, PublicKeyOrID: clientCert.Certificate[0], ServerPublicKey: dmCert.Certificate[0], SecretKey: keyDER, ServerID: u16(1)}},
		Servers:  map[uint16]ServerConfig{0: {ShortID: 1, Lifetime: 86400, Binding: "U"}},
	})
	c := testclient.NewBootstrap(testclient.Config{Endpoint: ep, Version: "1.1", Lifetime: 86400, Binding: "U"})
	c13(c, ModeX509, "", "")
	c.Set(p("/0/1/0"), lwm2m.String("coaps://"+bsAddr))
	if err := c.DialDTLS(bsAddr, testclient.X509Config(clientCert, k.pool, "127.0.0.1")...); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	fin, result := h.bootstrap(c, c.BootstrapQuery(nil))
	if fin != codes.Changed || result.Err != nil || result.Endpoint != ep || result.Identity.Mode != server.ModeX509 || result.Identity.CertCN != ep {
		t.Fatalf("bootstrap finish %v result %+v", fin, result)
	}
	for path, want := range map[string]int64{"/0/0/2": 2, "/0/0/10": 1, "/1/0/0": 1, "/1/0/1": 86400} {
		if v, ok := c.Get(p(path)); !ok || v.Int != want {
			t.Fatalf("%s = %v, want %d", path, v, want)
		}
	}
	for path, want := range map[string]string{"/0/0/0": uri, "/1/0/7": "U"} {
		if v, ok := c.Get(p(path)); !ok || v.Str != want {
			t.Fatalf("%s = %v, want %s", path, v, want)
		}
	}
	certValue, certOK := c.Get(p("/0/0/3"))
	trustValue, trustOK := c.Get(p("/0/0/4"))
	keyValue, keyOK := c.Get(p("/0/0/5"))
	if !certOK || !trustOK || !keyOK || !slices.Equal(certValue.Bytes, clientCert.Certificate[0]) || !slices.Equal(trustValue.Bytes, dmCert.Certificate[0]) || !slices.Equal(keyValue.Bytes, keyDER) {
		t.Fatal("provisioned credentials differ")
	}
	key, err := x509.ParsePKCS8PrivateKey(keyValue.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	trust, err := x509.ParseCertificate(trustValue.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(trust)
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if err := c.DialDTLS(dmAddr.String(), testclient.X509Config(tls.Certificate{Certificate: [][]byte{certValue.Bytes}, PrivateKey: key}, roots, "127.0.0.1")...); err != nil {
		t.Fatal(err)
	}
	r, err := c.Register(h.ctx)
	mustCode(t, r, err, codes.Created)
	if len(r.Location) != 2 || r.Location[0] != "rd" || r.Location[1] == "" {
		t.Fatalf("location %v", r.Location)
	}
	reg, ok := dm.Store().ByEndpoint(ep)
	if !ok || reg.ID != r.Location[1] || reg.Identity.Mode != server.ModeX509 || reg.Identity.CertCN != ep || reg.Peer() == nil || reg.Peer().Binding() != "U" {
		t.Fatalf("registration %+v", reg)
	}
	format := lwm2m.FormatTLV
	response, err := dm.Read(h.ctx, ep, p("/3/0"), server.ReadOptions{Accept: &format})
	if err != nil {
		t.Fatal(err)
	}
	if response.Code != codes.Content || !response.HasFormat || response.ContentFormat != format || response.DecodeErr != nil {
		t.Fatalf("read %+v", response)
	}
}
