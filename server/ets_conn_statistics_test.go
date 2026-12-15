package server_test

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

// Synthetic values exercise server exchanges with our UDP test client only.
func etsConnStatClient(t *testing.T, h *harness, endpoint string) (*testclient.Client, []lwm2m.Node) {
	t.Helper()
	c := h.device(testclient.Config{Endpoint: endpoint, Version: "1.1"})
	values := make([]lwm2m.Node, 0, 7)
	for i := 0; i < 6; i++ {
		path := p(fmt.Sprintf("/7/0/%d", i))
		values = append(values, lwm2m.ValueNode(path, lwm2m.Integer(0)))
		c.Set(path, lwm2m.Integer(0))
	}
	values = append(values, lwm2m.ValueNode(p("/7/0/8"), lwm2m.Integer(0)))
	c.Set(p("/7/0/8"), lwm2m.Integer(0))
	// Model one deterministic sample on Start. Stop preserves the sample.
	c.SetOverride(func(r testclient.Request) (codes.Code, *lwm2m.ContentFormat, []byte, bool) {
		if r.Code == codes.POST && r.Path == "/7/0/6" {
			c.Set(p("/7/0/2"), lwm2m.Integer(42))
			return codes.Changed, nil, nil, true
		}
		if r.Code == codes.POST && r.Path == "/7/0/7" {
			return codes.Changed, nil, nil, true
		}
		return 0, nil, nil, false
	})
	r, err := c.Register(h.ctx)
	mustCode(t, r, err, "2.01")
	return c, values
}

func etsConnStatExecute(t *testing.T, h *harness, c *testclient.Client, ep, path string) {
	t.Helper()
	r, err := h.srv.Execute(h.ctx, ep, p(path), "")
	mustResp(t, r, err, "2.04")
	req, ok := c.LastRequest()
	if !ok || req.Code != codes.POST || req.Path != path {
		t.Fatalf("execute request = %+v", req)
	}
}

func etsConnStatWritePeriod(t *testing.T, h *harness, c *testclient.Client, ep string, value int64) {
	t.Helper()
	path := p("/7/0/8")
	r, err := h.srv.Write(h.ctx, ep, path, []lwm2m.Node{lwm2m.ValueNode(path, lwm2m.Integer(value))}, server.WriteOptions{})
	mustResp(t, r, err, "2.04")
	req, ok := c.LastRequest()
	if !ok || req.Code != codes.PUT || req.Path != "/7/0/8" {
		t.Fatalf("write request = %+v", req)
	}
}

func etsConnStatRead(t *testing.T, h *harness, c *testclient.Client, ep string, want []lwm2m.Node) {
	t.Helper()
	r, err := h.srv.Read(h.ctx, ep, p("/7/0"), server.ReadOptions{})
	mustResp(t, r, err, "2.05")
	req, ok := c.LastRequest()
	if !ok || req.Code != codes.GET || req.Path != "/7/0" || req.Observe != nil {
		t.Fatalf("read request = %+v", req)
	}
	etsConnValues(t, r, want)
}

func TestETSConnStatCollection(t *testing.T) {
	h := newHarness(t)
	c, want := etsConnStatClient(t, h, "ets-901")
	etsConnStatExecute(t, h, c, "ets-901", "/7/0/6")
	etsConnStatExecute(t, h, c, "ets-901", "/7/0/7")
	want[2] = lwm2m.ValueNode(p("/7/0/2"), lwm2m.Integer(42))
	etsConnStatRead(t, h, c, "ets-901", want)
}

func TestETSConnStatWritePeriod(t *testing.T) {
	h := newHarness(t)
	c, want := etsConnStatClient(t, h, "ets-905")
	etsConnStatRead(t, h, c, "ets-905", want)
	etsConnStatWritePeriod(t, h, c, "ets-905", 30)
	want[6] = lwm2m.ValueNode(p("/7/0/8"), lwm2m.Integer(30))
	etsConnStatRead(t, h, c, "ets-905", want)
}

func TestETSConnStatObserve(t *testing.T) {
	h := newHarness(t)
	c, want := etsConnStatClient(t, h, "ets-910")
	attrs := []string{"pmin=2", "pmax=10"}
	etsWriteAttrs(t, h, c, "ets-910", "/7/0", attrs...)
	if got := c.Attributes(p("/7/0")); !slices.Equal(got, attrs) {
		t.Fatalf("attributes = %v", got)
	}
	etsConnStatWritePeriod(t, h, c, "ets-910", 0)
	ob, initial, err := h.srv.Observe(h.ctx, "ets-910", p("/7/0"), server.ObserveOptions{})
	mustResp(t, initial, err, "2.05")
	if ob == nil {
		t.Fatal("missing observation")
	}
	req, ok := c.LastRequest()
	if !ok || req.Code != codes.GET || req.Path != "/7/0" || req.Observe == nil || *req.Observe != 0 {
		t.Fatalf("observe request = %+v", req)
	}
	etsConnValues(t, initial, want)
	etsConnStatExecute(t, h, c, "ets-910", "/7/0/6")
	n, ok := waitNotification(h, ob, 5*time.Second)
	if !ok {
		t.Fatal("updated notification not delivered")
	}
	if n.Response.Code != codes.Content {
		t.Fatalf("notification code = %v", n.Response.Code)
	}
	want[2] = lwm2m.ValueNode(p("/7/0/2"), lwm2m.Integer(42))
	etsConnValues(t, n.Response, want)
	etsConnStatExecute(t, h, c, "ets-910", "/7/0/7")
	r, err := h.srv.CancelObservation(h.ctx, ob, true)
	mustResp(t, r, err, "2.05")
}
