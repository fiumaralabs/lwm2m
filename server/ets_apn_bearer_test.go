package server_test

import (
	"bytes"
	"slices"
	"testing"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

// These are scripted UDP clients, not cellular or WLAN hardware.
func TestETSAPNConfiguration(t *testing.T) {
	h := newHarness(t)
	const ep = "ets-1250"
	c := h.device(testclient.Config{Endpoint: ep, Version: "1.1"})
	c.Set(p("/11/0/0"), lwm2m.String("first"))
	c.Set(p("/10/0/11/0"), lwm2m.Objlnk(11, 0))
	r, err := c.Register(h.ctx)
	mustCode(t, r, err, "2.01")
	location := c.Location()
	before, ok := h.srv.Store().ByEndpoint(ep)
	if !ok || before.HasInstance(11, 1) {
		t.Fatal("unexpected initial registration")
	}
	f := lwm2m.FormatTLV
	added := []lwm2m.Node{lwm2m.ValueNode(p("/11/1/0"), lwm2m.String("second")), lwm2m.ValueNode(p("/11/1/3"), lwm2m.Boolean(false)), lwm2m.ValueNode(p("/11/1/4"), lwm2m.Integer(3))}
	rsp, err := h.srv.Create(h.ctx, ep, p("/11"), added, &f)
	mustResp(t, rsp, err, "2.01")
	if !slices.Equal(rsp.Location, []string{"11", "1"}) {
		t.Fatalf("location = %v", rsp.Location)
	}
	req, ok := c.LastRequest()
	if !ok || req.Code != codes.POST || req.Path != "/11" || req.Format == nil || *req.Format != f || len(req.Body) == 0 {
		t.Fatalf("create = %+v", req)
	}
	for _, n := range added {
		if v, ok := c.Get(n.Path); !ok || !v.Equal(n.Value) {
			t.Fatalf("created %s = %+v", n.Path, v)
		}
	}
	rsp, err = h.srv.TriggerUpdate(h.ctx, ep, "")
	mustResp(t, rsp, err, "2.04")
	req, ok = c.LastRequest()
	if !ok || req.Code != codes.POST || req.Path != "/1/0/8" {
		t.Fatalf("trigger = %+v", req)
	}
	// The test client sends an empty triggered Update. Script the object-list Update explicitly.
	r, err = c.Update(h.ctx, nil, []byte(c.ObjectLinks()))
	mustCode(t, r, err, "2.04")
	reg, ok := h.srv.Store().ByEndpoint(ep)
	if !ok || reg.ID != location || !reg.HasInstance(11, 0) || !reg.HasInstance(11, 1) {
		t.Fatalf("updated registration = %+v", reg)
	}
	path := p("/11/1/3")
	rsp, err = h.srv.Write(h.ctx, ep, path, []lwm2m.Node{lwm2m.ValueNode(path, lwm2m.Boolean(true))}, server.WriteOptions{Format: &f})
	mustResp(t, rsp, err, "2.04")
	req, ok = c.LastRequest()
	if !ok || req.Code != codes.PUT || req.Path != path.String() || req.Format == nil || *req.Format != f || !bytes.Equal(req.Body, []byte{0xc1, 3, 1}) {
		t.Fatalf("write = %+v", req)
	}
	// Simulate the client applying its APN selection. This does not test modem behavior.
	c.Set(p("/10/0/11/0"), lwm2m.Objlnk(11, 1))
	etsCellularRead(t, h, c, ep, "/10/0/11", []lwm2m.Node{lwm2m.ValueNode(p("/10/0/11/0"), lwm2m.Objlnk(11, 1))})
}

func TestETSBearerSelection(t *testing.T) {
	h := newHarness(t)
	const ep = "ets-1350"
	key := []byte("0123456789abcdef") // Test-only PSK.
	if err := h.srv.Security().Put(server.SecurityInfo{Endpoint: ep, PSKIdentity: ep, PSKKey: key}); err != nil {
		t.Fatal(err)
	}
	cfg := testclient.Config{Endpoint: ep, Version: "1.1", PSKIdentity: ep, PSKKey: key}
	c := h.device(cfg)
	c.Set(p("/10/0/4"), lwm2m.Integer(3600))
	c.Set(p("/11/0/0"), lwm2m.String("first"))
	c.Set(p("/12/0/1"), lwm2m.Boolean(false))
	c.Set(p("/12/0/3"), lwm2m.Integer(0))
	r, err := c.RegisterRaw(h.ctx, c.RegisterQuery(), []byte(c.ObjectLinks()+",</13>"), true)
	mustCode(t, r, err, "2.01")
	location := c.Location()
	initial, ok := h.srv.Store().ByEndpoint(ep)
	if !ok || initial.HasInstance(13, 0) {
		t.Fatal("unexpected initial registration")
	}
	initialAddr := initial.RemoteAddr().String()
	f := lwm2m.FormatTLV
	path := p("/13/0/0/0")
	rsp, err := h.srv.Create(h.ctx, ep, p("/13"), []lwm2m.Node{lwm2m.ValueNode(path, lwm2m.Integer(7))}, &f)
	mustResp(t, rsp, err, "2.01")
	if !slices.Equal(rsp.Location, []string{"13", "0"}) {
		t.Fatalf("location = %v", rsp.Location)
	}
	req, ok := c.LastRequest()
	if !ok || req.Code != codes.POST || req.Path != "/13" || req.Format == nil || *req.Format != f || len(req.Body) == 0 {
		t.Fatalf("create = %+v", req)
	}
	// The test client's create decoder does not yet know the new object's schema.
	if v, ok := c.Get(path); !ok || !v.Equal(lwm2m.Opaque([]byte{7})) {
		t.Fatalf("created preferred bearer = %+v", v)
	}
	// Simulate bearer change using another UDP client and explicit state transfer.
	wlan := h.device(cfg)
	for _, n := range []lwm2m.Node{lwm2m.ValueNode(p("/10/0/4"), lwm2m.Integer(3600)), lwm2m.ValueNode(p("/11/0/0"), lwm2m.String("first")), lwm2m.ValueNode(p("/12/0/1"), lwm2m.Boolean(true)), lwm2m.ValueNode(p("/12/0/3"), lwm2m.Integer(1)), lwm2m.ValueNode(path, lwm2m.Integer(7))} {
		wlan.Set(n.Path, n.Value)
	}
	r, err = wlan.Raw(h.ctx, codes.POST, "/rd/"+location, nil, fmtPtr(lwm2m.FormatLinkFormat), []byte(wlan.ObjectLinks()))
	mustCode(t, r, err, "2.04")
	reg, ok := h.srv.Store().ByEndpoint(ep)
	if !ok || reg.ID != location || !reg.HasInstance(13, 0) || reg.RemoteAddr().String() == initialAddr {
		t.Fatalf("updated registration = %+v", reg)
	}
	etsCellularRead(t, h, wlan, ep, "/12/0", []lwm2m.Node{lwm2m.ValueNode(p("/12/0/1"), lwm2m.Boolean(true)), lwm2m.ValueNode(p("/12/0/3"), lwm2m.Integer(1))})
	rsp, err = h.srv.Write(h.ctx, ep, path, []lwm2m.Node{lwm2m.ValueNode(path, lwm2m.Integer(1))}, server.WriteOptions{Format: &f})
	mustResp(t, rsp, err, "2.04")
	req, ok = wlan.LastRequest()
	if !ok || req.Code != codes.PUT || req.Path != path.String() || req.Format == nil || *req.Format != f {
		t.Fatalf("write = %+v", req)
	}
	if v, ok := wlan.Get(path); !ok || v.Int != 1 {
		t.Fatalf("written preferred bearer = %+v", v)
	}
	r, err = c.Update(h.ctx, nil, []byte(c.ObjectLinks()))
	mustCode(t, r, err, "2.04")
	reg, ok = h.srv.Store().ByEndpoint(ep)
	if !ok || reg.ID != location || !reg.HasInstance(13, 0) || reg.RemoteAddr().String() != initialAddr {
		t.Fatalf("return registration = %+v", reg)
	}
	etsCellularRead(t, h, c, ep, "/10", []lwm2m.Node{lwm2m.ValueNode(p("/10/0/4"), lwm2m.Integer(3600))})
}
