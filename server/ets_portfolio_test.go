package server_test

import (
	"bytes"
	"fmt"
	"slices"
	"testing"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

// Portfolio scenarios exercise a simulated UDP client, not physical hardware.
func etsPortfolioClient(t *testing.T, h *harness, ep string) (*testclient.Client, []lwm2m.Node) {
	t.Helper()
	c := h.device(testclient.Config{Endpoint: ep, Version: "1.1", Format: lwm2m.FormatTLV})
	values := []string{"Host Device ID #1", " Host Develce Manufacturer #1", " Host Device Model #1", " Host Device Software Version #1"}
	nodes := make([]lwm2m.Node, 0, len(values))
	for i, value := range values {
		node := lwm2m.ValueNode(p(fmt.Sprintf("/16/0/0/%d", i)), lwm2m.String(value))
		nodes = append(nodes, node)
		c.Set(node.Path, node.Value)
	}
	r, err := c.Register(h.ctx)
	mustCode(t, r, err, "2.01")
	return c, nodes
}

func etsPortfolioDiscover(t *testing.T, h *harness, c *testclient.Client, ep, path string, want map[string]map[string]string) {
	t.Helper()
	r, err := h.srv.Discover(h.ctx, ep, p(path), nil)
	mustResp(t, r, err, "2.05")
	etsCheckWire(t, c, codes.GET, path, nil, true)
	etsCheckLinks(t, r, want)
}

func TestETSPortfolioCreate(t *testing.T) {
	h := newHarness(t)
	const ep = "ets-1630"
	c, want := etsPortfolioClient(t, h, ep)
	etsPortfolioDiscover(t, h, c, ep, "/16/0", map[string]map[string]string{"/16/0": {}, "/16/0/0": {"dim": "4"}})
	added := []lwm2m.Node{
		lwm2m.ValueNode(p("/16/1/0/0"), lwm2m.String("Host Device ID #2")),
		lwm2m.ValueNode(p("/16/1/0/1"), lwm2m.String("Host Device Model #2")),
	}
	format := lwm2m.FormatTLV
	r, err := h.srv.Create(h.ctx, ep, p("/16"), added, &format)
	mustResp(t, r, err, "2.01")
	if !slices.Equal(r.Location, []string{"16", "1"}) {
		t.Fatalf("location = %v", r.Location)
	}
	req, ok := c.LastRequest()
	// 0x88 includes the one-byte length flag. The spec prints 0x80 instead.
	expected := append([]byte{0x08, 0x01, 0x2e, 0x88, 0x00, 0x2b, 0x48, 0x00, 0x11}, []byte("Host Device ID #2")...)
	expected = append(expected, 0x48, 0x01, 0x14)
	expected = append(expected, []byte("Host Device Model #2")...)
	if !ok || req.Code != codes.POST || req.Path != "/16" || req.Format == nil || *req.Format != format || !bytes.Equal(req.Body, expected) {
		t.Fatalf("create request = %+v, body = %x, want %x", req, req.Body, expected)
	}
	etsPortfolioDiscover(t, h, c, ep, "/16/1", map[string]map[string]string{"/16/1": {}, "/16/1/0": {"dim": "2"}})
	etsPortfolioDiscover(t, h, c, ep, "/16", map[string]map[string]string{"/16": {}, "/16/0": {}, "/16/0/0": {"dim": "4"}, "/16/1": {}, "/16/1/0": {"dim": "2"}})
	r, err = h.srv.Read(h.ctx, ep, p("/16"), server.ReadOptions{Accept: &format})
	mustResp(t, r, err, "2.05")
	req, ok = c.LastRequest()
	if !ok || req.Code != codes.GET || req.Path != "/16" || req.Accept == nil || *req.Accept != format || !r.HasFormat || r.ContentFormat != format {
		t.Fatalf("read request = %+v, response = %+v", req, r)
	}
	etsConnValues(t, r, append(want, added...))
}

func TestETSPortfolioDeleteAll(t *testing.T) {
	h := newHarness(t)
	const ep = "ets-1635"
	c, _ := etsPortfolioClient(t, h, ep)
	etsPortfolioDiscover(t, h, c, ep, "/16/0", map[string]map[string]string{"/16/0": {}, "/16/0/0": {"dim": "4"}})
	// The ETS says "2.04 Deleted"; CoAP Deleted is 2.02.
	r, err := h.srv.Delete(h.ctx, ep, p("/16/0"))
	mustResp(t, r, err, "2.02")
	etsCheckWire(t, c, codes.DELETE, "/16/0", nil, false)
	etsPortfolioDiscover(t, h, c, ep, "/16", map[string]map[string]string{"/16": {}})
}
