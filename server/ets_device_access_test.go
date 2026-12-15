package server_test

import (
	"bytes"
	"testing"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

// ETS 1.1-int-651 has inconsistent step references and its JSON form spells
// the timezone "[Europe/Paris]"; the TLV form specifies "Europe/Paris".
// This exchange exercises the server with our UDP test client only.
func TestETSDeviceAccess(t *testing.T) {
	h := newHarness(t)
	c := testclient.New(testclient.Config{Endpoint: "ets-651", Version: "1.1", Format: lwm2m.FormatTLV})
	initial := []lwm2m.Node{
		lwm2m.ValueNode(p("/3/0/13"), lwm2m.Time(1700000000)),
		lwm2m.ValueNode(p("/3/0/14"), lwm2m.String("+00:00")),
		lwm2m.ValueNode(p("/3/0/15"), lwm2m.String("Etc/UTC")),
	}
	for _, n := range initial {
		c.Set(n.Path, n.Value)
	}
	if err := c.Dial(h.addr); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	registered, err := c.Register(h.ctx)
	mustCode(t, registered, err, "2.01")
	format := lwm2m.FormatTLV
	read := func(want []lwm2m.Node) []lwm2m.Node {
		t.Helper()
		r, err := h.srv.Read(h.ctx, "ets-651", p("/3/0"), server.ReadOptions{Accept: &format})
		mustResp(t, r, err, "2.05")
		req, ok := c.LastRequest()
		if !ok || req.Code != codes.GET || req.Path != "/3/0" || req.Accept == nil || *req.Accept != format {
			t.Fatalf("wire read = %+v", req)
		}
		if r.DecodeErr != nil || !lwm2m.NodesEqual(r.Nodes, want) {
			t.Fatalf("read values = %v, decode error = %v; want %v", lwm2m.FormatNodes(r.Nodes), r.DecodeErr, lwm2m.FormatNodes(want))
		}
		return r.Nodes
	}
	saved := read(initial)
	values := []lwm2m.Node{
		lwm2m.ValueNode(p("/3/0/13"), lwm2m.Time(1367491215)),
		lwm2m.ValueNode(p("/3/0/14"), lwm2m.String("+02:00")),
		lwm2m.ValueNode(p("/3/0/15"), lwm2m.String("Europe/Paris")),
	}
	r, err := h.srv.Write(h.ctx, "ets-651", p("/3/0"), values, server.WriteOptions{Mode: server.PartialUpdate, Format: &format})
	mustResp(t, r, err, "2.04")
	req, ok := c.LastRequest()
	wire := []byte{0xc4, 0x0d, 0x51, 0x82, 0x42, 0x8f, 0xc6, 0x0e, 0x2b, 0x30, 0x32, 0x3a, 0x30, 0x30, 0xc8, 0x0f, 0x0c, 0x45, 0x75, 0x72, 0x6f, 0x70, 0x65, 0x2f, 0x50, 0x61, 0x72, 0x69, 0x73}
	if !ok || req.Code != codes.POST || req.Path != "/3/0" || req.Format == nil || *req.Format != format || !bytes.Equal(req.Body, wire) {
		t.Fatalf("wire partial update = %+v, body = %x; want %x", req, req.Body, wire)
	}
	read(values)
	r, err = h.srv.Write(h.ctx, "ets-651", p("/3/0"), saved, server.WriteOptions{Mode: server.Replace, Format: &format})
	mustResp(t, r, err, "2.04")
	req, ok = c.LastRequest()
	if !ok || req.Code != codes.PUT || req.Path != "/3/0" || req.Format == nil || *req.Format != format {
		t.Fatalf("wire restore = %+v", req)
	}
	read(initial)
}
