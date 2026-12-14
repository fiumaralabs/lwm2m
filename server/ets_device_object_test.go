package server_test

import (
	"testing"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

// These tests exercise the server against our own UDP test client, not real devices.
func TestETSDeviceFirmwareRead(t *testing.T) {
	h := newHarness(t)
	c := h.device(testclient.Config{Endpoint: "ets-652", Version: "1.1"})
	c.Set(p("/3/0/3"), lwm2m.String("1.2.3"))
	r, err := c.Register(h.ctx)
	mustCode(t, r, err, "2.01")
	response, err := h.srv.Read(h.ctx, "ets-652", p("/3/0/3"), server.ReadOptions{})
	mustResp(t, response, err, "2.05")
	req, ok := c.LastRequest()
	if !ok || req.Code != codes.GET || req.Path != "/3/0/3" || req.Accept != nil {
		t.Fatalf("wire read = %+v", req)
	}
	want := []lwm2m.Node{lwm2m.ValueNode(p("/3/0/3"), lwm2m.String("1.2.3"))}
	if !response.HasFormat || response.ContentFormat != lwm2m.FormatText || response.DecodeErr != nil || !lwm2m.NodesEqual(response.Nodes, want) {
		t.Fatalf("response = %+v", response)
	}
}

func TestETSDeviceCreateRejected(t *testing.T) {
	h := newHarness(t)
	c := h.device(testclient.Config{Endpoint: "ets-680", Version: "1.1"})
	c.SetOverride(func(r testclient.Request) (codes.Code, *lwm2m.ContentFormat, []byte, bool) {
		if r.Code == codes.POST && r.Path == "/3" {
			return codes.MethodNotAllowed, nil, nil, true
		}
		return 0, nil, nil, false
	})
	r, err := c.Register(h.ctx)
	mustCode(t, r, err, "2.01")
	before, ok := h.srv.Store().ByEndpoint("ets-680")
	if !ok {
		t.Fatal("registration missing")
	}
	response, err := h.srv.Create(h.ctx, "ets-680", p("/3"), []lwm2m.Node{lwm2m.ValueNode(p("/3/1/0"), lwm2m.String("maker"))}, nil)
	mustResp(t, response, err, "4.05")
	req, ok := c.LastRequest()
	if !ok || req.Code != codes.POST || req.Path != "/3" {
		t.Fatalf("wire create = %+v", req)
	}
	after, ok := h.srv.Store().ByEndpoint("ets-680")
	if !ok || before.ID != after.ID || after.HasInstance(3, 1) {
		t.Fatalf("registration changed: %+v", after)
	}
}
