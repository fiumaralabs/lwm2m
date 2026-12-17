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

// TestETSDiscardedRegisterUpdate scripts the client side of ETS 1.1-int-105.
func TestETSDiscardedRegisterUpdate(t *testing.T) {
	h := newHarness(t)
	c := h.device(testclient.Config{Endpoint: "ets-discarded", Lifetime: 60, Binding: "U"})
	r, err := c.Register(h.ctx)
	mustCode(t, r, err, "2.01")
	old := c.Location()
	if old == "" {
		t.Fatal("missing registration location")
	}
	h.ev.wait(t, func(e server.Event) bool {
		x, ok := e.(server.Registered)
		return ok && x.Registration.Endpoint == "ets-discarded" && x.Registration.ID == old
	})
	path := p("/1/0/1")
	resp, err := h.srv.Write(h.ctx, "ets-discarded", path, []lwm2m.Node{lwm2m.ValueNode(path, lwm2m.Integer(20))}, server.WriteOptions{})
	mustResp(t, resp, err, "2.04")
	if got, ok := c.Get(path); !ok || !got.Equal(lwm2m.Integer(20)) {
		t.Fatalf("client lifetime = %v, exists = %v", got, ok)
	}
	// A separate NoSec peer removes the registration without informing the client.
	other := h.device(testclient.Config{Endpoint: "ets-other"})
	r, err = other.Raw(h.ctx, codes.DELETE, "/rd/"+old, nil, nil, nil)
	mustCode(t, r, err, "2.02")
	h.ev.wait(t, func(e server.Event) bool {
		x, ok := e.(server.Deregistered)
		return ok && x.Registration.Endpoint == "ets-discarded" && x.Registration.ID == old && x.Reason == server.ReasonDeregistered
	})
	r, err = c.Update(h.ctx, nil, nil)
	mustCode(t, r, err, "4.04")
	r, err = c.Register(h.ctx)
	mustCode(t, r, err, "2.01")
	if c.Location() == "" || c.Location() == old {
		t.Fatalf("new location = %q, old = %q", c.Location(), old)
	}
	h.ev.wait(t, func(e server.Event) bool {
		x, ok := e.(server.Registered)
		return ok && x.Registration.Endpoint == "ets-discarded" && x.Registration.ID == c.Location()
	})
	if reg, ok := h.srv.Store().ByEndpoint("ets-discarded"); !ok || reg.ID != c.Location() {
		t.Fatalf("new registration = %+v, exists = %v", reg, ok)
	}
}

// TestETSExtendingLifetime scripts the client side of ETS 1.1-int-107.
func TestETSExtendingLifetime(t *testing.T) {
	h := newHarness(t)
	c := h.device(testclient.Config{Endpoint: "ets-extend", Lifetime: 60, Binding: "U"})
	if q := c.RegisterQuery(); !slices.Contains(q, "b=U") || !slices.Contains(q, "lt=60") {
		t.Fatalf("registration query = %v", q)
	}
	r, err := c.Register(h.ctx)
	mustCode(t, r, err, "2.01")
	if reg, ok := h.srv.Store().ByEndpoint("ets-extend"); !ok || reg.Lifetime != 60*time.Second {
		t.Fatalf("initial registration = %+v, exists = %v", reg, ok)
	}
	path := p("/1/0/1")
	resp, err := h.srv.Write(h.ctx, "ets-extend", path, []lwm2m.Node{lwm2m.ValueNode(path, lwm2m.Integer(120))}, server.WriteOptions{})
	mustResp(t, resp, err, "2.04")
	if got, ok := c.Get(path); !ok || !got.Equal(lwm2m.Integer(120)) {
		t.Fatalf("client lifetime = %v, exists = %v", got, ok)
	}
	r, err = c.Update(h.ctx, []string{"lt=120"}, nil)
	mustCode(t, r, err, "2.04")
	if reg, ok := h.srv.Store().ByEndpoint("ets-extend"); !ok || reg.Lifetime != 120*time.Second {
		t.Fatalf("updated registration = %+v, exists = %v", reg, ok)
	}
	// The Write also updates the server's deadline. Reset the registered
	// lifetime via an Update so a subsequent lt=120 must change it.
	r, err = c.Update(h.ctx, []string{"lt=60"}, nil)
	mustCode(t, r, err, "2.04")
	if reg, ok := h.srv.Store().ByEndpoint("ets-extend"); !ok || reg.Lifetime != 60*time.Second {
		t.Fatalf("reset registration = %+v, exists = %v", reg, ok)
	}
	r, err = c.Update(h.ctx, []string{"lt=120"}, nil)
	mustCode(t, r, err, "2.04")
	if reg, ok := h.srv.Store().ByEndpoint("ets-extend"); !ok || reg.Lifetime != 120*time.Second {
		t.Fatalf("updated registration = %+v, exists = %v", reg, ok)
	}
}
