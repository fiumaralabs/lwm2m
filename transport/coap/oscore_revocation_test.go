package coap

import (
	"testing"

	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/testclient"
)

func TestOSCORERemovedPeerCannotExchange(t *testing.T) {
	for _, mutation := range []string{"remove", "replace"} {
		t.Run(mutation, func(t *testing.T) {
			h := newHarness(t)
			o := h.b.EnableOSCORE()
			cp := clientParams("revoked")
			if err := o.Put("pump", cp.Reverse()); err != nil {
				t.Fatal(err)
			}
			c := h.oscoreDevice(testclient.Config{Endpoint: "pump"}, cp)
			r, err := c.Register(h.ctx)
			oscoreCode(t, r, err, "2.01", true)
			c.SetLocation(r.Location[1])
			if mutation == "remove" {
				if !o.Remove("pump") {
					t.Fatal("context not removed")
				}
			} else if err := o.Put("pump", clientParams("new").Reverse()); err != nil {
				t.Fatal(err)
			}
			r, err = c.Update(h.ctx, nil)
			oscoreCode(t, r, err, "4.01", false)
			if _, err := h.srv.Read(h.ctx, "pump", p("/3/0/0"), server.ReadOptions{}); err == nil {
				t.Fatal("server used revoked peer for a new exchange")
			}
		})
	}
}
