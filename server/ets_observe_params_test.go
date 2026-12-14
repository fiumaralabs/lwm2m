package server_test

import (
	"errors"
	"slices"
	"testing"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

// These exchanges exercise the server against our UDP test client, not a
// third-party client's timing conformance. Explicit Notify avoids 15s sleeps.
func etsObserveParameters(t *testing.T, attached, query []string) {
	t.Helper()
	h := newHarness(t)
	c := h.device(testclient.Config{Endpoint: "ets-observe", Version: "1.2"})
	c.Set(p("/3/0/7/0"), lwm2m.Integer(3800))
	c.Set(p("/3/0/7/1"), lwm2m.Integer(5000))
	r, err := c.Register(h.ctx)
	mustCode(t, r, err, "2.01")
	if len(attached) != 0 {
		etsWriteAttrs(t, h, c, "ets-observe", "/3/0/7", attached...)
		if got := c.Attributes(p("/3/0/7")); !slices.Equal(got, attached) {
			t.Fatalf("attached attributes = %v, want %v", got, attached)
		}
	}
	ob, response, err := h.srv.Observe(h.ctx, "ets-observe", p("/3/0/7"), server.ObserveOptions{Query: query})
	mustResp(t, response, err, "2.05")
	if ob == nil || !slices.Equal(ob.Query, query) {
		t.Fatalf("observation = %+v, want parameters %v", ob, query)
	}
	req, ok := c.LastRequest()
	if !ok || req.Code != codes.GET || req.Path != "/3/0/7" || req.Observe == nil || *req.Observe != 0 || !slices.Equal(req.Queries, query) {
		t.Fatalf("Observe request = %+v", req)
	}
	want := []lwm2m.Node{
		lwm2m.ValueNode(p("/3/0/7/0"), lwm2m.Integer(3800)),
		lwm2m.ValueNode(p("/3/0/7/1"), lwm2m.Integer(5000)),
	}
	if response.DecodeErr != nil || !lwm2m.NodesEqual(response.Nodes, want) {
		t.Fatalf("initial content = %v, decode error = %v", lwm2m.FormatNodes(response.Nodes), response.DecodeErr)
	}
	if result, err := c.Notify(h.ctx, req.Token); err != nil || result != testclient.NotifyAcked {
		t.Fatalf("notification result = %v, error = %v", result, err)
	}
	n := notification(t, h, ob)
	if n.Response.DecodeErr != nil || !lwm2m.NodesEqual(n.Response.Nodes, want) {
		t.Fatalf("notification content = %v, decode error = %v", lwm2m.FormatNodes(n.Response.Nodes), n.Response.DecodeErr)
	}
	if got := c.Attributes(p("/3/0/7")); !slices.Equal(got, attached) {
		t.Fatalf("Observe changed attached attributes: %v, want %v", got, attached)
	}
	before := len(c.Requests())
	if _, _, err := h.srv.Observe(h.ctx, "ets-observe", p("/3/0/7"), server.ObserveOptions{Query: []string{"pmin=invalid"}}); !errors.Is(err, server.ErrBadRequest) {
		t.Fatalf("invalid parameter error = %v", err)
	}
	if len(c.Requests()) != before {
		t.Fatal("invalid Observe sent a request")
	}
}

func TestETSObserveParameters(t *testing.T) {
	etsObserveParameters(t, nil, []string{"pmin=5", "pmax=15"})
}

func TestETSObserveParametersOverrideAttributes(t *testing.T) {
	etsObserveParameters(t, []string{"pmin=5", "pmax=60"}, []string{"pmin=5", "pmax=10"})
}
