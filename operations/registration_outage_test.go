package operations_test

import (
	"encoding/json"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/operations"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

// failingRegistrations cannot look up an endpoint while down is set.
type failingRegistrations struct {
	server.Store
	server.CheckedStore
	down     atomic.Bool
	failures atomic.Int64
}

func (s *failingRegistrations) ByEndpointChecked(ep string) (*server.Registration, bool, error) {
	if s.down.Load() {
		s.failures.Add(1)
		return nil, false, fmt.Errorf("lookup: %w", server.ErrRegistrationUnavailable)
	}
	return s.CheckedStore.ByEndpointChecked(ep)
}

func (s *failingRegistrations) ByEndpoint(ep string) (*server.Registration, bool) {
	r, ok, _ := s.ByEndpointChecked(ep)
	return r, ok
}

// A failed registration lookup does not mean that the device is gone or
// asleep. Its operation must be sent once the store answers again, without
// waiting for the device's next message.
func TestDeliveryAfterFailedRegistrationLookup(t *testing.T) {
	for _, whenOffline := range []string{"queue", "reject"} {
		t.Run(whenOffline, func(t *testing.T) {
			st := server.NewMemoryStore()
			regs := &failingRegistrations{Store: st, CheckedStore: server.Checked(st)}
			h := setup(t, operations.ExecutorOptions{}, func(c *server.Config) { c.Store = regs })
			c := h.register(t)
			entered, release := make(chan struct{}, 2), make(chan struct{})
			c.SetOverride(func(testclient.Request) (codes.Code, *lwm2m.ContentFormat, []byte, bool) {
				entered <- struct{}{}
				<-release
				return 0, nil, nil, false
			})
			h.submit(t, "read", `{"paths":["/3/0/0"]}`)
			<-entered
			next := operations.New("t", "dev", "read", json.RawMessage(`{"paths":["/3/0/0"]}`), nil, time.Now())
			next.WhenOffline = whenOffline
			if _, err := h.e.Submit(h.ctx, "t", next); err != nil {
				t.Fatal(err)
			}
			regs.down.Store(true)
			close(release) // The end of the first read starts the next one.
			for deadline := time.Now().Add(time.Second); regs.failures.Load() == 0; time.Sleep(time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatal("no lookup failed")
				}
			}
			regs.down.Store(false)
			h.wait(t, next, operations.Succeeded)
		})
	}
}
