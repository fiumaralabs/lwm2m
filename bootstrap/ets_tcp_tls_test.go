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

// TestETSTCPTLSCertificate simulates ETS 1.1-int-404, including both TLS legs.
func TestETSTCPTLSCertificate(t *testing.T) {
	h := newHarness(t)
	k := newPKI(t)
	const ep = "ets-404"
	dm := server.New(server.Config{RequestTimeout: 5 * time.Second})
	t.Cleanup(func() { _ = dm.Close() })
	binding := coap.New(dm)
	t.Cleanup(func() { _ = binding.Close() })
	listenerTLS := &tls.Config{Certificates: []tls.Certificate{k.leaf(t, "server")}, ClientCAs: k.pool, ClientAuth: tls.RequireAndVerifyClientCert}
	bsAddr, err := h.bs.ListenTLS("127.0.0.1:0", listenerTLS)
	if err != nil {
		t.Fatal(err)
	}
	dmAddr, err := binding.ListenTLS("127.0.0.1:0", listenerTLS)
	if err != nil {
		t.Fatal(err)
	}
	for _, addr := range []string{bsAddr.String(), dmAddr.String()} {
		bad := testclient.NewTCP(testclient.Config{Endpoint: ep})
		badTLS := &tls.Config{RootCAs: k.pool, Certificates: []tls.Certificate{newPKI(t).leaf(t, ep)}, NextProtos: []string{"coap"}}
		if err := bad.Dial(addr, badTLS); err == nil {
			_ = bad.Close()
			t.Fatalf("untrusted client certificate accepted by %s", addr)
		}
	}
	for _, sec := range []server.SecurityStore{h.sec, dm.Security()} {
		if err := sec.Put(server.SecurityInfo{Endpoint: ep, X509: true}); err != nil {
			t.Fatal(err)
		}
	}
	clientCert := k.leaf(t, ep)
	clientKey, err := x509.MarshalPKCS8PrivateKey(clientCert.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	serverCert := listenerTLS.Certificates[0].Certificate[0]
	h.put(ep, &BootstrapConfig{
		Security: map[uint16]SecurityConfig{0: {URI: "coaps+tcp://" + dmAddr.String(), SecurityMode: ModeX509, PublicKeyOrID: clientCert.Certificate[0], ServerPublicKey: serverCert, SecretKey: clientKey, ServerID: u16(1)}},
		Servers:  map[uint16]ServerConfig{0: {ShortID: 1, Lifetime: 300, Binding: "T"}},
	})
	b := testclient.NewBootstrap(testclient.Config{Endpoint: ep, Version: "1.1", Lifetime: 300, Binding: "T"})
	c13(b, ModeX509, "", "")
	b.Set(p("/0/1/0"), lwm2m.String("coaps+tcp://"+bsAddr.String()))
	tc := &testclient.TCPClient{Client: b.Client}
	clientTLS := &tls.Config{RootCAs: k.pool, Certificates: []tls.Certificate{clientCert}, NextProtos: []string{"coap"}}
	if err := tc.Dial(bsAddr.String(), clientTLS); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tc.Close() })
	r, err := b.BootstrapRequestWith(func() (*testclient.Response, error) { return tc.Raw(h.ctx, codes.POST, "/bs", nil, nil, nil) })
	mustCode(t, r, err, codes.Changed)
	if fin, err := b.WaitFinish(h.ctx); err != nil || fin != codes.Changed {
		t.Fatalf("bootstrap finish %v: %v", fin, err)
	}
	if result := h.result(); result.Err != nil || result.Endpoint != ep || result.Identity.Mode != server.ModeX509 || result.Identity.CertCN != ep {
		t.Fatalf("bootstrap result %+v", result)
	}
	if uri, ok := b.Get(p("/0/0/0")); !ok || uri.Str != "coaps+tcp://"+dmAddr.String() {
		t.Fatalf("server URI %v", uri)
	}
	if v, ok := b.Get(p("/1/0/7")); !ok || v.Str != "T" {
		t.Fatalf("binding %v", v)
	}
	certValue, certOK := b.Get(p("/0/0/3"))
	trustValue, trustOK := b.Get(p("/0/0/4"))
	keyValue, keyOK := b.Get(p("/0/0/5"))
	if !certOK || !trustOK || !keyOK || !slices.Equal(trustValue.Bytes, serverCert) {
		t.Fatal("bootstrap credentials missing or server certificate differs")
	}
	key, err := x509.ParsePKCS8PrivateKey(keyValue.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	clientTLS = &tls.Config{RootCAs: k.pool, Certificates: []tls.Certificate{{Certificate: [][]byte{certValue.Bytes}, PrivateKey: key}}, NextProtos: []string{"coap"}}
	if err := tc.Close(); err != nil {
		t.Fatal(err)
	}
	if err := tc.Dial(dmAddr.String(), clientTLS); err != nil {
		t.Fatal(err)
	}
	if got, want := tc.RegisterQuery(), []string{"ep=ets-404", "lt=300", "lwm2m=1.1", "b=T"}; !slices.Equal(got, want) {
		t.Fatalf("query %v", got)
	}
	if got := tc.ObjectLinks(); got != "</1/0>,</3/0>" {
		t.Fatalf("links %q", got)
	}
	r, err = tc.Register(h.ctx)
	mustCode(t, r, err, codes.Created)
	if len(r.Location) != 2 || r.Location[0] != "rd" || r.Location[1] == "" {
		t.Fatalf("location %v", r.Location)
	}
	reg, ok := dm.Store().ByEndpoint(ep)
	if !ok || reg.Identity.Mode != server.ModeX509 || reg.Identity.CertCN != ep || reg.Binding != "T" || reg.Peer() == nil || reg.Peer().Binding() != "T" || reg.ID != r.Location[1] {
		t.Fatalf("registration %+v", reg)
	}
	response, err := dm.Read(h.ctx, ep, p("/3/0"), server.ReadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if response.Code != codes.Content || !response.HasFormat || response.DecodeErr != nil {
		t.Fatalf("read %+v", response)
	}
	req, ok := tc.LastRequest()
	if !ok || req.Code != codes.GET || req.Path != "/3/0" || req.Accept != nil {
		t.Fatalf("read request %+v", req)
	}
}
