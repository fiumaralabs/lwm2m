package coap

import (
	"testing"

	"github.com/fiumaralabs/lwm2m/security/oscore"
)

func TestOSCORERemoveWaitsForInProgressLookup(t *testing.T) {
	h := newHarness(t)
	o := h.b.EnableOSCORE()
	started := make(chan struct{})
	release := make(chan struct{})
	o.Lookup = func(_ []byte, _ string) (string, oscore.Params, bool, error) {
		close(started)
		<-release
		return "pump", clientParams("lookup").Reverse(), true, nil
	}
	loaded := make(chan error, 1)
	go func() { loaded <- o.load(nil, "pump") }()
	<-started
	removed := make(chan bool, 1)
	go func() { removed <- o.Remove("pump") }()
	close(release)
	if err := <-loaded; err != nil {
		t.Fatal(err)
	}
	if !<-removed {
		t.Fatal("lookup result was not invalidated")
	}
	if _, ok := o.Context("pump"); ok {
		t.Fatal("lookup resurrected deleted context")
	}
}
