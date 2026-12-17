package bootstrap

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

// TestETSBootstrapConfigConsistency simulates ETS 1.1-int-9 over UDP NoSec.
func TestETSBootstrapConfigConsistency(t *testing.T) {
	const sessionTimeout = 5 * time.Second
	const ep = "ets-int-9"
	h := newHarness(t, func(cfg *Config) { cfg.SessionTimeout = sessionTimeout })
	path := p("/1/0/5")
	h.put(ep, &BootstrapConfig{Writes: []Write{{Path: path, Nodes: []lwm2m.Node{lwm2m.ValueNode(path, lwm2m.Integer(86400))}}}})
	c := h.client(ep, testclient.Config{Version: "1.1"})

	ctx, cancel := context.WithTimeout(h.ctx, sessionTimeout)
	defer cancel()
	r, err := c.BootstrapRequest(ctx, c.BootstrapQuery(nil))
	mustCode(t, r, err, codes.Changed)
	fin, err := c.WaitFinish(ctx)
	if err != nil || fin != codes.NotAcceptable {
		t.Fatalf("Finish = %v, error %v; want 4.06", fin, err)
	}
	select {
	case result := <-h.results:
		if result.Endpoint != ep || !errors.Is(result.Err, ErrFinishRejected) {
			t.Fatalf("session result = %+v; want Finish rejection", result)
		}
		if len(result.Steps) != 2 || result.Steps[0].Code != codes.PUT || result.Steps[0].Path != path || result.Steps[0].Result != codes.Changed || result.Steps[1].Code != codes.POST || result.Steps[1].Result != codes.NotAcceptable {
			t.Fatalf("session steps = %+v; want successful write then rejected Finish", result.Steps)
		}
	case <-ctx.Done():
		t.Fatal("no session result within session timeout")
	}
	if got, want := methods(c.Requests()), "PUT /1/0/5, POST /bs"; got != want {
		t.Fatalf("requests %q, want %q", got, want)
	}
	if v, ok := c.Get(path); !ok || v.Int != 86400 {
		t.Fatalf("/1/0/5 = %v, present %v; want 86400", v, ok)
	}
}
