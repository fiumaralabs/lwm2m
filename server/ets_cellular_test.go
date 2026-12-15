package server_test

import (
	"bytes"
	"fmt"
	"testing"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

// These are simulated UDP exchanges, not physical cellular device tests.
func etsCellularClient(t *testing.T, h *harness, ep string, v11 bool) (*testclient.Client, []lwm2m.Node) {
	t.Helper()
	c := h.device(testclient.Config{Endpoint: ep, Version: "1.1"})
	want := []lwm2m.Node{
		lwm2m.ValueNode(p("/10/0/4"), lwm2m.Integer(3600)),
		lwm2m.ValueNode(p("/10/0/5"), lwm2m.Integer(600)),
		lwm2m.ValueNode(p("/10/0/6"), lwm2m.Integer(40)),
		lwm2m.ValueNode(p("/10/0/8"), lwm2m.Float(20.48)),
		lwm2m.ValueNode(p("/10/0/9"), lwm2m.Float(51.2)),
	}
	if v11 {
		want = append(want, lwm2m.ValueNode(p("/10/0/11/0"), lwm2m.Objlnk(11, 0)), lwm2m.ValueNode(p("/10/0/13"), lwm2m.Integer(3)), lwm2m.ValueNode(p("/10/0/14"), lwm2m.Integer(1)))
	}
	for _, n := range want {
		c.Set(n.Path, n.Value)
	}
	// The registry models eDRX as opaque; retain and check the ETS fixture's
	// IEEE 754 TLV bytes even though they are not decoded as floats.
	want[3].Value = lwm2m.Opaque([]byte{0x40, 0x34, 0x7a, 0xe1, 0x47, 0xae, 0x14, 0x7b})
	want[4].Value = lwm2m.Opaque([]byte{0x40, 0x49, 0x99, 0x99, 0x99, 0x99, 0x99, 0x9a})
	if v11 {
		// Resource 6 was removed in the registry's version 1.1 model.
		want[2].Value = lwm2m.Opaque([]byte{40})
		want[6].Value = lwm2m.Unsigned(3)
		want[7].Value = lwm2m.Unsigned(1)
	}
	if v11 {
		// The generic test client does not emit object versions in Discover.
		c.SetOverride(func(r testclient.Request) (codes.Code, *lwm2m.ContentFormat, []byte, bool) {
			if r.Code != codes.GET || r.Path != "/10" || r.Accept == nil || *r.Accept != lwm2m.FormatLinkFormat {
				return 0, nil, nil, false
			}
			f := lwm2m.FormatLinkFormat
			return codes.Content, &f, []byte(`</10>;ver="1.1",</10/0>,</10/0/4>,</10/0/5>,</10/0/6>,</10/0/8>,</10/0/9>,</10/0/11>,</10/0/13>,</10/0/14>`), true
		})
		r, err := c.RegisterRaw(h.ctx, c.RegisterQuery(), []byte(`</10>;ver="1.1",</10/0>`), true)
		mustCode(t, r, err, "2.01")
		reg, ok := h.srv.Store().ByEndpoint(ep)
		if !ok {
			t.Fatal("registration missing")
		}
		found := false
		for _, obj := range reg.Objects {
			if obj.ID == 10 && obj.Version == "1.1" {
				found = true
			}
		}
		if !found {
			t.Fatalf("object version missing: %+v", reg.Objects)
		}
	} else {
		r, err := c.Register(h.ctx)
		mustCode(t, r, err, "2.01")
	}
	return c, want
}

func etsCellularDiscover(t *testing.T, h *harness, c *testclient.Client, ep string) {
	t.Helper()
	r, err := h.srv.Discover(h.ctx, ep, p("/10"), nil)
	mustResp(t, r, err, "2.05")
	etsCheckWire(t, c, codes.GET, "/10", nil, true)
	want := map[string]map[string]string{"/10": {"ver": "1.1"}, "/10/0": {}}
	for _, id := range []int{4, 5, 6, 8, 9, 11, 13, 14} {
		want[fmt.Sprintf("/10/0/%d", id)] = map[string]string{}
	}
	etsCheckLinks(t, r, want)
}

func etsCellularRead(t *testing.T, h *harness, c *testclient.Client, ep, path string, want []lwm2m.Node) {
	t.Helper()
	format := lwm2m.FormatTLV
	r, err := h.srv.Read(h.ctx, ep, p(path), server.ReadOptions{Accept: &format})
	mustResp(t, r, err, "2.05")
	req, ok := c.LastRequest()
	if !ok || req.Code != codes.GET || req.Path != path || req.Accept == nil || *req.Accept != format {
		t.Fatalf("wire read: %+v", req)
	}
	if !r.HasFormat || r.ContentFormat != format {
		t.Fatalf("read format: %+v", r)
	}
	etsConnValues(t, r, want)
}

func TestETSCellularRead(t *testing.T) {
	h := newHarness(t)
	c, want := etsCellularClient(t, h, "ets-1200", false)
	etsCellularRead(t, h, c, "ets-1200", "/10/0", want)
}
func TestETSCellularVersionRead(t *testing.T) {
	h := newHarness(t)
	c, want := etsCellularClient(t, h, "ets-1201", true)
	etsCellularDiscover(t, h, c, "ets-1201")
	etsCellularRead(t, h, c, "ets-1201", "/10/0", want)
}
func TestETSCellularSetPSM(t *testing.T) {
	h := newHarness(t)
	c, _ := etsCellularClient(t, h, "ets-1202", true)
	etsCellularDiscover(t, h, c, "ets-1202")
	etsCellularRead(t, h, c, "ets-1202", "/10/0/13", []lwm2m.Node{lwm2m.ValueNode(p("/10/0/13"), lwm2m.Unsigned(3))})
	format := lwm2m.FormatTLV
	path := p("/10/0/14")
	r, err := h.srv.Write(h.ctx, "ets-1202", path, []lwm2m.Node{lwm2m.ValueNode(path, lwm2m.Unsigned(2))}, server.WriteOptions{Format: &format})
	mustResp(t, r, err, "2.04")
	req, ok := c.LastRequest()
	if !ok || req.Code != codes.PUT || req.Path != path.String() || req.Format == nil || *req.Format != format || !bytes.Equal(req.Body, []byte{0xc1, 0x0e, 0x02}) {
		t.Fatalf("wire write: %+v bytes %x", req, req.Body)
	}
	etsCellularRead(t, h, c, "ets-1202", "/10/0/14", []lwm2m.Node{lwm2m.ValueNode(path, lwm2m.Unsigned(2))})
}
