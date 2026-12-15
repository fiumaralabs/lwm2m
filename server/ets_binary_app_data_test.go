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

// These scenarios use the simulated UDP client, not physical hardware.
func TestETSBinaryAppDataObserve(t *testing.T) {
	h := newHarness(t)
	const ep = "ets-1900"
	c := h.device(testclient.Config{Endpoint: ep, Version: "1.1", Format: lwm2m.FormatTLV})
	instance := p("/19/0/0/0")
	initial := lwm2m.Opaque([]byte{0x00, 0x7b, 0xff})
	c.Set(instance, initial)
	c.SetOverride(func(r testclient.Request) (codes.Code, *lwm2m.ContentFormat, []byte, bool) {
		if r.Code != codes.GET || r.Path != "/19" || r.Accept == nil || *r.Accept != lwm2m.FormatLinkFormat {
			return 0, nil, nil, false
		}
		format := lwm2m.FormatLinkFormat
		return codes.Content, &format, []byte(`</19>;ver="1.0",</19/0>,</19/0/0>`), true
	})
	r, err := c.RegisterRaw(h.ctx, c.RegisterQuery(), []byte(`</19>;ver="1.0",</19/0>`), true)
	mustCode(t, r, err, "2.01")
	rsp, err := h.srv.Discover(h.ctx, ep, p("/19"), nil)
	mustResp(t, rsp, err, "2.05")
	etsCheckWire(t, c, codes.GET, "/19", nil, true)
	// The ETS expects 1.1, but the bundled Object 19 model is version 1.0.
	etsCheckLinks(t, rsp, map[string]map[string]string{"/19": {"ver": "1.0"}, "/19/0": {}, "/19/0/0": {}})
	attrs := []string{"pmin=300", "pmax=3600"}
	etsWriteAttrs(t, h, c, ep, "/19/0/0", attrs...)
	if got := c.Attributes(p("/19/0/0")); !slices.Equal(got, attrs) {
		t.Fatalf("attributes = %v, want %v", got, attrs)
	}
	format := lwm2m.FormatTLV
	ob, rsp, err := h.srv.Observe(h.ctx, ep, p("/19/0/0"), server.ObserveOptions{Accept: &format})
	mustResp(t, rsp, err, "2.05")
	if ob == nil {
		t.Fatal("missing observation")
	}
	req, ok := c.LastRequest()
	if !ok || req.Code != codes.GET || req.Path != "/19/0/0" || req.Observe == nil || *req.Observe != 0 || req.Accept == nil || *req.Accept != format {
		t.Fatalf("observe request = %+v", req)
	}
	etsConnValues(t, rsp, []lwm2m.Node{lwm2m.ValueNode(instance, initial)})
	changed := lwm2m.Opaque([]byte{0x00, 0x42, 0xfe, 0xff})
	c.Set(instance, changed)
	// Explicit Notify tests delivery without claiming pmin/pmax timing conformance.
	if result, err := c.Notify(h.ctx, req.Token); err != nil || result != testclient.NotifyAcked {
		t.Fatalf("notification result = %v, error = %v", result, err)
	}
	n := notification(t, h, ob)
	if n.Response.Code != codes.Content {
		t.Fatalf("notification code = %v", n.Response.Code)
	}
	etsConnValues(t, n.Response, []lwm2m.Node{lwm2m.ValueNode(instance, changed)})
}

func TestETSBinaryAppDataWrite(t *testing.T) {
	h := newHarness(t)
	const ep = "ets-1901"
	c := h.device(testclient.Config{Endpoint: ep, Version: "1.1"})
	path := p("/19/1/0/0")
	c.Set(path, lwm2m.Opaque([]byte{0}))
	r, err := c.Register(h.ctx)
	mustCode(t, r, err, "2.01")
	data := []byte{0x00, 0xff, 0x80, 0x42, 0x00}
	format := lwm2m.FormatOpaque
	rsp, err := h.srv.Write(h.ctx, ep, path, []lwm2m.Node{lwm2m.ValueNode(path, lwm2m.Opaque(data))}, server.WriteOptions{Format: &format})
	mustResp(t, rsp, err, "2.04")
	req, ok := c.LastRequest()
	if !ok || req.Code != codes.PUT || req.Path != path.String() || req.Format == nil || *req.Format != format || !bytes.Equal(req.Body, data) {
		t.Fatalf("write request = %+v", req)
	}
	rsp, err = h.srv.Read(h.ctx, ep, path, server.ReadOptions{Accept: &format})
	mustResp(t, rsp, err, "2.05")
	req, ok = c.LastRequest()
	if !ok || req.Code != codes.GET || req.Path != path.String() || req.Accept == nil || *req.Accept != format {
		t.Fatalf("read request = %+v", req)
	}
	if !rsp.HasFormat || rsp.ContentFormat != format {
		t.Fatalf("read format = %+v", rsp)
	}
	etsConnValues(t, rsp, []lwm2m.Node{lwm2m.ValueNode(path, lwm2m.Opaque(data))})
}
