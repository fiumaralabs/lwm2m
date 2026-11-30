package coap

import (
 "testing"
 "github.com/fiumaralabs/lwm2m/security/oscore"
 "github.com/fiumaralabs/lwm2m/testclient"
)

func TestOSCOREInvalidStoredContextRejectsPlainRegister(t *testing.T) {
 h := newHarness(t)
 o := h.b.EnableOSCORE()
 o.Lookup = func(kid []byte, endpoint string) (string, oscore.Params, bool) { return endpoint, oscore.Params{}, true }
 c := h.device(testclient.Config{Endpoint: "broken"})
 r, err := c.Register(h.ctx)
 mustCode(t, r, err, "4.01")
}
