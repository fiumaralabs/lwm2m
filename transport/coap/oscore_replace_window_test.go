package coap

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/security/oscore"
	"github.com/fiumaralabs/lwm2m/testclient"
)

// An unprotected Register is refused when the credential of its endpoint is
// replaced between the lookup and the decision (#1074).
//
// Another request installs the context during the lookup, so the lookup finds
// it there and has only endLoad left to do, which waits for peerMu. The test
// holds peerMu and removes the context meanwhile, as Remove does.
func TestOSCOREPlainRegisterRefusedWhileCredentialReplaced(t *testing.T) {
	h := newHarness(t)
	o := h.b.EnableOSCORE()
	params := clientParams("pump").Reverse()
	c := h.device(testclient.Config{Endpoint: "pump"})
	// If the lookup is slow to get to endLoad, it installs the context again
	// after the removal and the window was missed: wait longer then.
	var delay atomic.Int64
	o.Lookup = func(_ []byte, ep string) (string, oscore.Params, bool, error) {
		if err := o.Put(ep, params); err != nil {
			t.Error(err)
		}
		o.peerMu.Lock()
		time.AfterFunc(time.Duration(delay.Load()), func() {
			defer o.peerMu.Unlock()
			o.Responder.Remove(ep)
			o.changedLocked(ep)
		})
		return ep, params, true, nil
	}
	for wait := 20 * time.Millisecond; ; wait *= 4 {
		delay.Store(int64(wait))
		r, err := c.Register(h.ctx)
		mustCode(t, r, err, "4.01")
		if _, ok := h.srv.Store().ByEndpoint("pump"); ok {
			t.Fatal("an unprotected Register was stored for an endpoint with an OSCORE credential")
		}
		if _, missed := o.Get("pump"); !missed {
			return
		}
		if wait > time.Second {
			t.Fatal("the context was never removed between the lookup and the decision")
		}
		o.Remove("pump")
	}
}

// An endpoint that has a credential all the time is never reported as one
// without, however often the credential is replaced (#1074).
func TestOSCOREBoundWhileCredentialReplaced(t *testing.T) {
	h := newHarness(t)
	o := h.b.EnableOSCORE()
	var current atomic.Pointer[oscore.Params]
	replace := func() {
		p := clientParams("pump").Reverse()
		current.Store(&p)
		o.Remove("pump")
	}
	replace()
	o.Lookup = func(_ []byte, ep string) (string, oscore.Params, bool, error) {
		return ep, *current.Load(), true, nil
	}
	var wrong, calls atomic.Int64
	var wg sync.WaitGroup
	stop := make(chan struct{})
	for range 8 {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				calls.Add(1)
				if bound, err := o.bound("pump"); err != nil {
					t.Errorf("bound: %v", err)
					return
				} else if !bound {
					wrong.Add(1)
				}
			}
		})
	}
	for range 5000 {
		replace()
	}
	close(stop)
	wg.Wait()
	if n := wrong.Load(); n != 0 {
		t.Fatalf("%d of %d checks found no credential", n, calls.Load())
	}
}

// What an unprotected Register gets when the credential changes during its
// lookup, which makes the server read it again.
func TestOSCOREPlainRegisterWhenCredentialChangesDuringLookup(t *testing.T) {
	for _, tc := range []struct {
		name    string
		found   bool
		err     error
		want    string
		lookups int64
	}{
		{"replaced", true, nil, "4.01", 2},
		{"deleted", false, nil, "2.01", 4}, // the core checks before and after it stores the Register
		{"second lookup fails", false, errors.New("database down"), "5.03", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			o := h.b.EnableOSCORE()
			params := clientParams("pump").Reverse()
			var lookups atomic.Int64
			o.Lookup = func(_ []byte, ep string) (string, oscore.Params, bool, error) {
				if lookups.Add(1) > 1 {
					return ep, params, tc.found, tc.err
				}
				o.Remove(ep)
				return ep, params, true, nil
			}
			r, err := h.device(testclient.Config{Endpoint: "pump"}).Register(h.ctx)
			mustCode(t, r, err, tc.want)
			if n := lookups.Load(); n != tc.lookups {
				t.Fatalf("%d lookups, want %d", n, tc.lookups)
			}
		})
	}
}
