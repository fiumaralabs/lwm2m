package server_test

import (
	"bytes"
	"testing"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

// These exchanges use a simulated UDP client, not physical hardware.
func TestETSEventLogStart(t *testing.T) {
	h := newHarness(t)
	const ep = "ets-2000"
	c := h.device(testclient.Config{Endpoint: ep, Version: "1.1"})
	path := p("/20/0/4011")
	c.Set(p("/20/0/4013"), lwm2m.Integer(3))
	r, err := c.Register(h.ctx)
	mustCode(t, r, err, "2.01")
	// ETS 2000's PUT/GET contradicts the bundled Object 20 model: LogStart
	// is Execute-only. Exercise POST instead, without claiming client effects.
	args := "0='100'"
	rsp, err := h.srv.Execute(h.ctx, ep, path, args)
	mustResp(t, rsp, err, "2.04")
	req, ok := c.LastRequest()
	if !ok || req.Code != codes.POST || req.Path != path.String() || req.Format == nil || *req.Format != lwm2m.FormatText || !bytes.Equal(req.Body, []byte(args)) {
		t.Fatalf("execute request = %+v", req)
	}
}

func TestETSEventLogRead(t *testing.T) {
	h := newHarness(t)
	const ep = "ets-2001"
	c := h.device(testclient.Config{Endpoint: ep, Version: "1.1", Format: lwm2m.FormatTLV})
	want := []lwm2m.Node{
		lwm2m.ValueNode(p("/20/0/4010"), lwm2m.Integer(0)),
		lwm2m.ValueNode(p("/20/0/4013"), lwm2m.Integer(3)),
		lwm2m.ValueNode(p("/20/0/4014"), lwm2m.Opaque([]byte{0x00, 0x7b, 0xff})),
	}
	for _, n := range want {
		c.Set(n.Path, n.Value)
	}
	r, err := c.Register(h.ctx)
	mustCode(t, r, err, "2.01")
	format := lwm2m.FormatTLV
	rsp, err := h.srv.Read(h.ctx, ep, p("/20/0"), server.ReadOptions{Accept: &format})
	mustResp(t, rsp, err, "2.05")
	req, ok := c.LastRequest()
	if !ok || req.Code != codes.GET || req.Path != "/20/0" || req.Accept == nil || *req.Accept != format {
		t.Fatalf("read request = %+v", req)
	}
	if !rsp.HasFormat || rsp.ContentFormat != format {
		t.Fatalf("read format = %+v", rsp)
	}
	etsConnValues(t, rsp, want)
}
