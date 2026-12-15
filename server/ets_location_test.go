package server_test

import (
	"slices"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

// These exchanges use our UDP test client, not physical or third-party devices.
func etsLocationClient(t *testing.T, h *harness, endpoint string) (*testclient.Client, []lwm2m.Node) {
	t.Helper()
	c := h.device(testclient.Config{Endpoint: endpoint, Version: "1.1"})
	want := []lwm2m.Node{
		lwm2m.ValueNode(p("/6/0/0"), lwm2m.Float(51.5)),
		lwm2m.ValueNode(p("/6/0/1"), lwm2m.Float(-0.125)),
		lwm2m.ValueNode(p("/6/0/5"), lwm2m.Time(1700000000)),
	}
	for _, n := range want {
		c.Set(n.Path, n.Value)
	}
	r, err := c.Register(h.ctx)
	mustCode(t, r, err, "2.01")
	return c, want
}

func etsLocationValues(t *testing.T, r *server.Response, want []lwm2m.Node) {
	t.Helper()
	if r.DecodeErr != nil || !lwm2m.NodesEqual(r.Nodes, want) {
		t.Fatalf("values = %v, decode error = %v; want %v", lwm2m.FormatNodes(r.Nodes), r.DecodeErr, lwm2m.FormatNodes(want))
	}
}

func TestETSLocationRead(t *testing.T) {
	h := newHarness(t)
	c, want := etsLocationClient(t, h, "ets-801")
	r, err := h.srv.Read(h.ctx, "ets-801", p("/6/0"), server.ReadOptions{})
	mustResp(t, r, err, "2.05")
	req, ok := c.LastRequest()
	if !ok || req.Code != codes.GET || req.Path != "/6/0" || req.Observe != nil {
		t.Fatalf("wire read = %+v", req)
	}
	etsLocationValues(t, r, want)
}

func TestETSLocationObserve(t *testing.T) {
	h := newHarness(t)
	c, want := etsLocationClient(t, h, "ets-810")
	attrs := []string{"pmin=2", "pmax=10"}
	r, err := h.srv.WriteAttributes(h.ctx, "ets-810", p("/6/0"), attrs)
	mustResp(t, r, err, "2.04")
	req, ok := c.LastRequest()
	if !ok || req.Code != codes.PUT || req.Path != "/6/0" || !slices.Equal(req.Queries, attrs) || len(req.Body) != 0 || req.Format != nil {
		t.Fatalf("wire Write-Attributes = %+v", req)
	}
	if got := c.Attributes(p("/6/0")); !slices.Equal(got, attrs) {
		t.Fatalf("client attributes = %v, want %v", got, attrs)
	}
	ob, initial, err := h.srv.Observe(h.ctx, "ets-810", p("/6/0"), server.ObserveOptions{})
	mustResp(t, initial, err, "2.05")
	if ob == nil {
		t.Fatal("missing observation")
	}
	req, ok = c.LastRequest()
	if !ok || req.Code != codes.GET || req.Path != "/6/0" || req.Observe == nil || *req.Observe != 0 {
		t.Fatalf("wire Observe = %+v", req)
	}
	etsLocationValues(t, initial, want)
	c.Set(p("/6/0/0"), lwm2m.Float(52.5))
	want[0] = lwm2m.ValueNode(p("/6/0/0"), lwm2m.Float(52.5))
	n, ok := waitNotification(h, ob, 5*time.Second)
	if !ok {
		t.Fatal("updated notification not delivered")
	}
	if n.Response.Code != codes.Content {
		t.Fatalf("notification code = %v", n.Response.Code)
	}
	etsLocationValues(t, n.Response, want)
}
