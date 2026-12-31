package bootstrap

import (
	"sync"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/internal/conntest"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

// A plain UDP listener at its limit of peers closes idle ones for new ones. A
// client in a bootstrap session is not closed, though it is never registered.
func TestPeerLimit(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	h := newHarness(t, func(c *Config) { c.MaxPeers = 3 })
	h.put("dev", c1("coaps://server.example.com:5684", "id", "0123456789abcdef"))
	c := h.client("dev", testclient.Config{})
	var once sync.Once
	c.SetOverride(func(testclient.Request) (codes.Code, *lwm2m.ContentFormat, []byte, bool) {
		once.Do(func() { close(entered); <-release })
		return 0, nil, nil, false
	})
	r, err := c.BootstrapRequest(h.ctx, c.BootstrapQuery(nil))
	mustCode(t, r, err, codes.Changed)
	<-entered
	time.Sleep(1200 * time.Millisecond) // idle, but with a request in flight
	if conntest.PeerLimit(t, h.udp, 8) == 0 {
		t.Error("8 addresses were served at once, want at most 3 kept")
	}
	close(release)
	if fin, err := c.WaitFinish(h.ctx); err != nil || fin != codes.Changed {
		t.Fatalf("Finish: %v %v", fin, err)
	}
	if res := h.result(); res.Err != nil {
		t.Error(res.Err)
	}
}
