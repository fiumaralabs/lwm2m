package coap

import (
	"bytes"
	"fmt"
	"sync"
	"testing"

	"github.com/fiumaralabs/lwm2m/security/oscore"
)

// A credential that is changed while its lookup runs must not be used: after
// Remove only a new lookup counts.
func TestOSCORERemoveDuringLookup(t *testing.T) {
	for _, call := range []string{"lookup", "snapshot"} {
		for _, replaced := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s replaced=%v", call, replaced), func(t *testing.T) { testOSCORERemoveDuringLookup(t, call, replaced) })
		}
	}
}

func testOSCORERemoveDuringLookup(t *testing.T, call string, replaced bool) {
	h := newHarness(t)
	o := h.b.EnableOSCORE()
	started, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	pause := func(at string) {
		if at == call {
			once.Do(func() { close(started); <-release })
		}
	}
	var mu sync.Mutex
	params, gen, exists := clientParams("lookup").Reverse(), [16]byte{1}, true
	stored := func() (oscore.Params, [16]byte, bool) {
		mu.Lock()
		defer mu.Unlock()
		return params, gen, exists
	}
	o.Lookup = func(_ []byte, _ string) (string, oscore.Params, bool, error) {
		p, _, ok := stored()
		pause("lookup")
		return "pump", p, ok, nil
	}
	o.CredentialSnapshot = func(string) (oscore.Params, [16]byte, bool, error) {
		p, g, ok := stored()
		pause("snapshot")
		return p, g, ok, nil
	}
	loaded := make(chan error, 1)
	go func() { _, err := o.load(nil, "pump"); loaded <- err }()
	<-started
	mu.Lock()
	params, gen, exists = clientParams("new").Reverse(), [16]byte{2}, replaced
	mu.Unlock()
	o.Remove("pump")
	close(release)
	if err := <-loaded; err != nil {
		t.Fatal(err)
	}
	c, ok := o.Context("pump")
	if ok != replaced {
		t.Fatalf("context loaded = %v, want %v", ok, replaced)
	}
	if want, _, _ := stored(); ok && !bytes.Equal(c.Params().MasterSecret, want.MasterSecret) {
		t.Fatal("the lookup brought back a revoked credential")
	}
}
