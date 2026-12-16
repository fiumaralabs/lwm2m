package server_test

import (
	"testing"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

// One simulated client's object store is shared by two transport sessions.
// testclient has one connection and one path-keyed attribute map per Client;
// the second session forwards downlinks to the first client's handler.
func etsMultiServer(t *testing.T, ep string) ([2]*harness, [2]*testclient.Client) {
	t.Helper()
	h := [2]*harness{newHarness(t), newHarness(t)}
	c := [2]*testclient.Client{h[0].device(testclient.Config{Endpoint: ep}), testclient.New(testclient.Config{Endpoint: ep})}
	c[1].SetOverride(func(r testclient.Request) (codes.Code, *lwm2m.ContentFormat, []byte, bool) {
		code, format, body := c[0].Handle(r)
		return code, format, body, true
	})
	if err := c[1].Dial(h[1].addr); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c[1].Close() })
	return h, c
}

func etsMultiRegister(t *testing.T, h [2]*harness, c [2]*testclient.Client, ep string) {
	t.Helper()
	for i := range h {
		if i == 0 {
			if _, ok := h[1].srv.Store().ByEndpoint(ep); ok {
				t.Fatal("server 2 received registration before being contacted")
			}
		}
		r, err := c[i].RegisterRaw(h[i].ctx, c[0].RegisterQuery(), []byte(c[0].ObjectLinks()), true)
		mustCode(t, r, err, "2.01")
		reg, ok := h[i].srv.Store().ByEndpoint(ep)
		if !ok || !reg.HasInstance(3, 0) || reg.RemoteAddr().String() != c[i].LocalAddr().String() {
			t.Fatalf("server %d registration = %+v", i+1, reg)
		}
		h[i].ev.wait(t, func(ev server.Event) bool {
			r, ok := ev.(server.Registered)
			return ok && r.Registration.Endpoint == ep && r.Replaced == nil
		})
	}
	for i := range h {
		h[i].ev.mu.Lock()
		var count int
		for _, ev := range h[i].ev.l {
			if _, ok := ev.(server.Registered); ok {
				count++
			}
		}
		h[i].ev.mu.Unlock()
		if count != 1 {
			t.Fatalf("server %d saw %d registrations, want 1", i+1, count)
		}
	}
}

func TestETSMultiServerRegistration(t *testing.T) {
	const ep = "ets-950"
	h, c := etsMultiServer(t, ep)
	etsMultiRegister(t, h, c, ep)
}

func TestETSMultiServerAttributes(t *testing.T) {
	const ep = "ets-951"
	h, c := etsMultiServer(t, ep)
	etsMultiRegister(t, h, c, ep)
	queries := [2][]string{{"pmin=2", "pmax=10"}, {"pmin=15", "pmax=50"}}
	for i := range h {
		r, err := h[i].srv.WriteAttributes(h[i].ctx, ep, p("/3/0"), queries[i])
		mustResp(t, r, err, "2.04")
		etsCheckWire(t, c[i], codes.PUT, "/3/0", queries[i], false)
	}
	// The shared testclient stores attributes by path, not by server, and its
	// Discover response omits attributes. Assert the server wire exchanges,
	// not client-side per-server attribute isolation.
	for i := range h {
		r, err := h[i].srv.Discover(h[i].ctx, ep, p("/3/0"), nil)
		mustResp(t, r, err, "2.05")
		etsCheckWire(t, c[i], codes.GET, "/3/0", nil, true)
	}
}
