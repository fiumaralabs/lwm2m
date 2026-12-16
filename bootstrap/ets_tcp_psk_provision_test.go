package bootstrap

import (
	"bytes"
	"crypto/tls"
	"testing"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

// TestETSTCPPSKProvisioning covers provisioning only, not ETS int-406:
// the available TCP TLS transport authenticates the bootstrap client by certificate.
func TestETSTCPPSKProvisioning(t *testing.T) {
	h := newHarness(t)
	k := newPKI(t)
	const ep = "ets-406-provision"
	const identity = "ets-406-server-id"
	const key = "ets-406-test-key-123456789"
	const uri = "coaps+tcp://localhost:5684"
	addr, err := h.bs.ListenTLS("127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{k.leaf(t, "server")}, ClientCAs: k.pool, ClientAuth: tls.RequireAndVerifyClientCert})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.sec.Put(server.SecurityInfo{Endpoint: ep, X509: true}); err != nil {
		t.Fatal(err)
	}
	h.put(ep, &BootstrapConfig{
		Security: map[uint16]SecurityConfig{0: {URI: uri, SecurityMode: ModePSK, PublicKeyOrID: Bytes(identity), SecretKey: Bytes(key), ServerID: u16(1)}},
		Servers:  map[uint16]ServerConfig{0: {ShortID: 1, Lifetime: 300, Binding: "T"}},
	})
	b := testclient.NewBootstrap(testclient.Config{Endpoint: ep, Version: "1.1", Lifetime: 300, Binding: "T"})
	c13(b, ModeX509, "", "")
	b.Set(p("/0/1/0"), lwm2m.String("coaps+tcp://"+addr.String()))
	tc := &testclient.TCPClient{Client: b.Client}
	if err := tc.Dial(addr.String(), &tls.Config{RootCAs: k.pool, Certificates: []tls.Certificate{k.leaf(t, ep)}, NextProtos: []string{"coap"}}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tc.Close() })
	r, err := b.BootstrapRequestWith(func() (*testclient.Response, error) { return tc.Raw(h.ctx, codes.POST, "/bs", nil, nil, nil) })
	mustCode(t, r, err, codes.Changed)
	if fin, err := b.WaitFinish(h.ctx); err != nil || fin != codes.Changed {
		t.Fatalf("bootstrap finish %v: %v", fin, err)
	}
	if result := h.result(); result.Err != nil || result.Endpoint != ep || result.Identity.Mode != server.ModeX509 {
		t.Fatalf("bootstrap result %+v", result)
	}
	for path, want := range map[string]string{"/0/0/0": uri, "/1/0/7": "T"} {
		if v, ok := b.Get(p(path)); !ok || v.Str != want {
			t.Fatalf("%s = %v", path, v)
		}
	}
	if v, ok := b.Get(p("/0/0/2")); !ok || v.Int != int64(ModePSK) {
		t.Fatalf("security mode %v", v)
	}
	for path, want := range map[string][]byte{"/0/0/3": []byte(identity), "/0/0/5": []byte(key)} {
		if v, ok := b.Get(p(path)); !ok || !bytes.Equal(v.Bytes, want) {
			t.Fatalf("%s not provisioned as expected", path)
		}
	}
}
