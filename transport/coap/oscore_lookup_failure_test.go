package coap

import (
	"errors"
	"github.com/fiumaralabs/lwm2m/security/oscore"
	"github.com/fiumaralabs/lwm2m/testclient"
	"testing"
)

func TestOSCOREInvalidStoredContextRejectsPlainRegister(t *testing.T) {
	h := newHarness(t)
	o := h.b.EnableOSCORE()
	o.Lookup = func(kid []byte, endpoint string) (string, oscore.Params, bool, error) {
		return endpoint, oscore.Params{}, true, nil
	}
	h.listenOn(t, "127.0.0.1:0") // Lookup must be set before serving
	c := h.device(testclient.Config{Endpoint: "broken"})
	r, err := c.Register(h.ctx)
	mustCode(t, r, err, "4.01")
}

// A failed credential lookup is not a refusal: the client must be able to retry.
func TestOSCOREFailedLookupAnswersUnavailable(t *testing.T) {
	h := newHarness(t)
	h.b.EnableOSCORE().Lookup = func([]byte, string) (string, oscore.Params, bool, error) {
		return "", oscore.Params{}, false, errors.New("database down")
	}
	h.listenOn(t, "127.0.0.1:0")
	r, err := h.device(testclient.Config{Endpoint: "plain"}).Register(h.ctx)
	mustCode(t, r, err, "5.03")
}
