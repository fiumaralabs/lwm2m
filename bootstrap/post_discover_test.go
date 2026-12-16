package bootstrap

import (
	"testing"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

func TestDiscoverAfterWrites(t *testing.T) {
	h := newHarness(t)
	cfg := c1("coap://server.example.com", "ep", "secret0123456789")
	cfg.DiscoverAfterWrites = true
	h.put("ep", cfg)
	c := h.client("ep", testclient.Config{})
	fin, res := h.bootstrap(c, c.BootstrapQuery(nil))
	if fin != codes.Changed || res.Err != nil {
		t.Fatalf("finish %v: %v", fin, res.Err)
	}
	if got, want := methods(c.Requests()), "PUT /0/0, PUT /1/0, GET /, POST /bs"; got != want {
		t.Fatalf("requests %q, want %q", got, want)
	}
	if len(res.Discover) == 0 {
		t.Fatal("missing discover result")
	}
}

func TestPostDiscoverTypedOrder(t *testing.T) {
	cfg := BootstrapConfig{DiscoverAfterWrites: true, Security: map[uint16]SecurityConfig{1: {}}, OSCORE: map[uint16]OSCOREConfig{1: {}}, Servers: map[uint16]ServerConfig{1: {}}}
	_, writes := cfg.plan(nil, false)
	want := []lwm2m.Path{p("/0/1"), p("/21/1"), p("/1/1")}
	for i := range want {
		if writes[i].Path != want[i] {
			t.Fatalf("write %d: %s, want %s", i, writes[i].Path, want[i])
		}
	}
}
