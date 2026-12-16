package coap

import (
	"testing"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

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
