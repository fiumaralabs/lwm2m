package coap

import (
	"bytes"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/security/oscore"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/plgd-dev/go-coap/v3/message"
	"github.com/plgd-dev/go-coap/v3/message/codes"
	"github.com/plgd-dev/go-coap/v3/udp/coder"
)

// TestETSOSCORE uses a simulated UDP peer, not physical hardware.
func TestETSOSCORE(t *testing.T) {
	h := newHarness(t)
	const ep = "ets-405"
	cp := clientParams("ets405")
	if err := h.b.EnableOSCORE().Put(ep, cp.Reverse()); err != nil {
		t.Fatal(err)
	}
	bad := cp
	bad.MasterSecret = append([]byte(nil), cp.MasterSecret...)
	bad.MasterSecret[0] ^= 0xff
	forged := h.oscoreDevice(testclient.Config{Endpoint: ep, Version: "1.1", Binding: "U"}, bad)
	cf := lwm2m.FormatLinkFormat
	r, err := forged.Raw(h.ctx, codes.POST, "/rd", forged.RegisterQuery(), &cf, []byte(forged.ObjectLinks()))
	oscoreCode(t, r, err, "4.00", false)
	if len(h.srv.Store().All()) != 0 {
		t.Fatal("wrong key created a registration")
	}

	px := newProxy(t, h.addr)
	h.addr = px.Addr()
	c := h.oscoreDevice(testclient.Config{Endpoint: ep, Version: "1.1", Binding: "U", Lifetime: 600}, cp)
	c.Set(p("/3/0/1"), lwm2m.String("Lightweight M2M Client"))
	links := c.ObjectLinks()
	if links != "</1/0>,</3/0>" {
		t.Fatalf("object links = %q", links)
	}
	query := append(c.RegisterQuery(), "sms=31612345678")
	r, err = c.Raw(h.ctx, codes.POST, "/rd", query, &cf, []byte(links))
	oscoreCode(t, r, err, "4.01", true)
	if len(r.Echo) == 0 || len(h.srv.Store().All()) != 0 {
		t.Fatal("first request was not challenged before registration")
	}
	r, err = c.Raw(h.ctx, codes.POST, "/rd", query, &cf, []byte(links), echoOpt(r.Echo))
	oscoreCode(t, r, err, "2.01", true)
	if len(r.Location) != 2 || r.Location[0] != "rd" || r.Location[1] == "" {
		t.Fatalf("location = %v", r.Location)
	}
	reg, ok := h.srv.Store().ByEndpoint(ep)
	if !ok || reg.ID != r.Location[1] || reg.Identity.Mode.String() != "oscore" || reg.Peer() == nil || reg.Peer().Binding() != "U" {
		t.Fatalf("registration = %+v", reg)
	}
	if reg.Endpoint != ep || reg.Version != "1.1" || reg.Lifetime != 600*time.Second || reg.Binding != "U" || reg.SMS != "31612345678" || reg.RawLinks != links {
		t.Fatalf("registration parameters = %+v", reg)
	}
	format := lwm2m.FormatTLV
	resp, err := h.srv.Read(h.ctx, ep, p("/3/0"), server.ReadOptions{Accept: &format})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Code != codes.Content || !resp.HasFormat || resp.ContentFormat != format || resp.DecodeErr != nil {
		t.Fatalf("read = %+v", resp)
	}
	req, ok := c.LastRequest()
	if !ok || req.Code != codes.GET || req.Path != "/3/0" {
		t.Fatalf("request = %+v", req)
	}
	want := []lwm2m.Node{
		lwm2m.ValueNode(p("/3/0/0"), lwm2m.String("Open Mobile Alliance")),
		lwm2m.ValueNode(p("/3/0/1"), lwm2m.String("Lightweight M2M Client")),
		lwm2m.ValueNode(p("/3/0/9"), lwm2m.Integer(100)),
		lwm2m.ValueNode(p("/3/0/16"), lwm2m.String("U")),
	}
	if !lwm2m.NodesEqual(resp.Nodes, want) {
		t.Fatalf("nodes = %v, want %v", resp.Nodes, want)
	}
	ds := px.since(0)
	if len(ds) != 6 {
		t.Fatalf("got %d wire datagrams, want 6", len(ds))
	}
	for i, d := range ds {
		m := message.Message{Options: make(message.Options, 0, 16)}
		if _, err := coder.DefaultCoder.Decode(d.data, &m); err != nil {
			t.Fatalf("datagram %d: %v", i, err)
		}
		if _, err := m.Options.GetBytes(oscore.OptionOSCORE); err != nil {
			t.Fatalf("datagram %d missing OSCORE: %v", i, err)
		}
		if m.Code != codes.POST && m.Code != codes.Changed {
			t.Fatalf("datagram %d outer code %v", i, m.Code)
		}
		if len(m.Payload) < 8 || bytes.Contains(m.Payload, []byte(links)) || bytes.Contains(m.Payload, []byte("Open Mobile Alliance")) {
			t.Fatalf("datagram %d payload not encrypted", i)
		}
	}
}
