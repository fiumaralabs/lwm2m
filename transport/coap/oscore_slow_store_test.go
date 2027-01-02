package coap

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/security/oscore"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/testclient"
)

type stuckSequences struct{ wait func() }

func (s stuckSequences) ReserveSequence([32]byte, uint64) (uint64, error) { s.wait(); return 0, nil }

// While a store call for the credential of one device hangs, other devices
// register, and credentials can be changed (#1054).
func TestOSCORESlowStoreDelaysOnlyItsDevice(t *testing.T) {
	for _, call := range []string{"lookup", "snapshot", "sequence", "downlink"} {
		t.Run(call, func(t *testing.T) {
			h := newHarness(t)
			o := h.b.EnableOSCORE()
			entered, release := make(chan struct{}, 10), make(chan struct{})
			var stuck atomic.Bool
			wait := func(at string) {
				if at == call && stuck.Load() {
					entered <- struct{}{}
					<-release
				}
			}
			slow := clientParams("slow")
			o.Lookup = func(_ []byte, ep string) (string, oscore.Params, bool, error) {
				if ep != "slow" {
					return "", oscore.Params{}, false, nil
				}
				wait("lookup")
				p := slow.Reverse()
				p.SequenceStore = stuckSequences{func() { wait("sequence") }}
				return ep, p, true, nil
			}
			other := clientParams("other")
			o.CredentialSnapshot = func(ep string) (oscore.Params, [16]byte, bool, error) {
				if ep == "slow" {
					wait("snapshot")
					wait("downlink")
					return slow.Reverse(), [16]byte{1}, true, nil
				}
				return other.Reverse(), [16]byte{2}, true, nil
			}
			done := make(chan struct{})
			if call == "downlink" {
				c := h.oscoreDevice(testclient.Config{Endpoint: "slow"}, slow)
				if _, err := o.load(nil, "slow"); err != nil {
					t.Fatal(err)
				}
				r, err := c.Register(h.ctx)
				oscoreCode(t, r, err, "2.01", true)
				stuck.Store(true)
				go func() {
					defer close(done)
					_, _ = h.srv.Read(h.ctx, "slow", p("/3/0/0"), server.ReadOptions{})
				}()
			} else {
				stuck.Store(true)
				go func() { defer close(done); _, _ = o.load(nil, "slow") }()
			}
			ok := make(chan struct{})
			defer func() { stuck.Store(false); close(release); <-done; <-ok }()
			select {
			case <-entered:
			case <-time.After(5 * time.Second):
				close(ok)
				t.Fatal("the store was not called")
			}

			go func() {
				defer close(ok)
				r, err := h.device(testclient.Config{Endpoint: "plain"}).Register(h.ctx)
				if err != nil || r.Code.String() != "Created" {
					t.Errorf("plain register = %v, %v", r, err)
				}
				if err := o.Put("other", other.Reverse()); err != nil {
					t.Error(err)
				}
				protected, err := h.oscoreDevice(testclient.Config{Endpoint: "other"}, other).Register(h.ctx)
				if err != nil || protected.Code.String() != "Created" {
					t.Errorf("OSCORE register = %v, %v", protected, err)
				}
				o.Remove("other")
			}()
			select {
			case <-ok:
			case <-time.After(3 * time.Second):
				t.Error("other devices wait for the slow store call")
			}
		})
	}
}
