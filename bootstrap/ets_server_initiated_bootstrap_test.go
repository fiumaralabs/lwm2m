package bootstrap

import (
	"strings"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/fiumaralabs/lwm2m/transport/coap"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

// TestETSServerInitiatedBootstrap simulates ETS 1.1-int-5 over UDP NoSec.
func TestETSServerInitiatedBootstrap(t *testing.T) {
	const ep = "ets-int-5"
	h := newHarness(t)
	dm := server.New(server.Config{RequestTimeout: 5 * time.Second, ShortServerID: 1})
	t.Cleanup(func() { _ = dm.Close() })
	transport := coap.New(dm)
	t.Cleanup(func() { _ = transport.Close() })
	addr, err := transport.ListenUDP("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	cfg := &BootstrapConfig{
		Security: map[uint16]SecurityConfig{0: {URI: "coap://" + addr.String(), SecurityMode: ModeNoSec, ServerID: u16(1)}},
		Servers:  map[uint16]ServerConfig{0: {ShortID: 1, Lifetime: 86400, Binding: "U"}},
		ToDelete: []string{"/0", "/1"},
	}
	h.put(ep, cfg)
	c := h.client(ep, testclient.Config{Version: "1.1", Lifetime: 600})
	c.Set(p("/0/0/0"), lwm2m.String("coap://"+addr.String()))
	c.Set(p("/0/0/1"), lwm2m.Boolean(false))
	c.Set(p("/0/0/2"), lwm2m.Integer(int64(ModeNoSec)))
	c.Set(p("/0/0/10"), lwm2m.Integer(1))
	c.Set(p("/1/0/0"), lwm2m.Integer(1))
	c.Set(p("/1/0/1"), lwm2m.Integer(600))
	c.Set(p("/1/0/7"), lwm2m.String("U"))
	triggered := make(chan testclient.Request, 1)
	c.SetBootstrapTrigger(func(r testclient.Request) { triggered <- r })
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if err := c.Dial(addr.String()); err != nil {
		t.Fatal(err)
	}
	r, err := c.Register(h.ctx)
	mustCode(t, r, err, codes.Created)
	if reg, ok := dm.Store().ByEndpoint(ep); !ok || reg.Lifetime != 600*time.Second {
		t.Fatalf("initial registration: %+v, present %v", reg, ok)
	}

	response, err := dm.TriggerBootstrap(h.ctx, ep)
	if err != nil || response == nil || response.Code != codes.Changed {
		t.Fatalf("trigger response %v, error %v", response, err)
	}
	select {
	case req := <-triggered:
		if req.Code != codes.POST || req.Path != "/1/0/9" {
			t.Fatalf("trigger request: %+v", req)
		}
	case <-h.ctx.Done():
		t.Fatal("bootstrap trigger not received")
	}
	start := len(c.Requests())
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if err := c.Dial(h.udp); err != nil {
		t.Fatal(err)
	}
	fin, result := h.bootstrap(c, c.BootstrapQuery(nil))
	if fin != codes.Changed || result.Err != nil || result.Endpoint != ep {
		t.Fatalf("finish %v, result %+v", fin, result)
	}
	if got, want := methods(c.Requests()[start:]), "DELETE /0, DELETE /1, PUT /0/0, PUT /1/0, POST /bs"; got != want {
		t.Fatalf("bootstrap requests %q, want %q", got, want)
	}
	wantCodes := []codes.Code{codes.Deleted, codes.Deleted, codes.Changed, codes.Changed, codes.Changed}
	if len(result.Steps) != len(wantCodes) {
		t.Fatalf("bootstrap steps: %+v", result.Steps)
	}
	for i, want := range wantCodes {
		if result.Steps[i].Result != want {
			t.Errorf("step %d: got %v, want %v", i, result.Steps[i].Result, want)
		}
	}
	if v, ok := c.Get(p("/1/0/1")); !ok || !v.Equal(lwm2m.Integer(86400)) {
		t.Fatalf("provisioned lifetime %v, present %v", v, ok)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if err := c.Dial(addr.String()); err != nil {
		t.Fatal(err)
	}
	query := c.RegisterQuery()
	for i := range query {
		if strings.HasPrefix(query[i], "lt=") {
			query[i] = "lt=86400"
		}
	}
	r, err = c.RegisterRaw(h.ctx, query, []byte(c.ObjectLinks()), true)
	mustCode(t, r, err, codes.Created)
	if reg, ok := dm.Store().ByEndpoint(ep); !ok || reg.Lifetime != 86400*time.Second {
		t.Fatalf("new registration: %+v, present %v", reg, ok)
	}
}
