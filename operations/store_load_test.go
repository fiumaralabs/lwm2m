package operations_test

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/operations"
)

// busyStore takes a while for each call and counts the calls.
type busyStore struct {
	operations.Operations
	latency           time.Duration
	gets, calls, most atomic.Int64
}

func (s *busyStore) call() func() {
	n := s.calls.Add(1)
	for most := s.most.Load(); n > most && !s.most.CompareAndSwap(most, n); most = s.most.Load() {
	}
	time.Sleep(s.latency)
	return func() { s.calls.Add(-1) }
}

func (s *busyStore) Pending(ctx context.Context, tenant, device string) ([]operations.Operation, error) {
	defer s.call()()
	return s.Operations.Pending(ctx, tenant, device)
}

func (s *busyStore) Get(ctx context.Context, tenant, id string) (operations.Operation, error) {
	s.gets.Add(1)
	defer s.call()()
	return s.Operations.Get(ctx, tenant, id)
}

func (s *busyStore) Update(ctx context.Context, tenant, id string, from operations.Status, c operations.Change) error {
	defer s.call()()
	return s.Operations.Update(ctx, tenant, id, from, c)
}

// The operations of a large job expire at the same time. That must leave
// connections of the store to others.
func TestManyExpiriesShareTheStore(t *testing.T) {
	const devices = 300
	h := setup(t, operations.ExecutorOptions{})
	h.e.Close()
	st := &busyStore{Operations: h.st}
	h.e = operations.NewExecutor(h.s, st, operations.ExecutorOptions{})
	defer h.e.Close()
	expires := time.Now().Add(500 * time.Millisecond)
	var ops []operations.Operation
	for i := range devices {
		o := operations.New("t", fmt.Sprint(i), "read", json.RawMessage(`{"paths":["/3/0/0"]}`), nil, time.Now())
		o.ExpiresAt = expires
		if _, err := h.e.Submit(h.ctx, "t", o); err != nil {
			t.Fatal(err)
		}
		ops = append(ops, o)
	}
	if !time.Now().Before(expires) {
		t.Skip("the machine is too slow to submit in time")
	}
	st.latency = time.Millisecond
	st.most.Store(0)
	for _, o := range ops {
		h.stored(t, o, operations.Expired)
	}
	if got := st.most.Load(); got > 40 {
		t.Errorf("%d store calls at once for %d expiries, want at most 40", got, devices)
	}
}

// A long wait asks the store ever less often, up to every 25 ms.
func TestWaitPollsLess(t *testing.T) {
	h := setup(t, operations.ExecutorOptions{})
	h.e.Close()
	st := &busyStore{Operations: h.st}
	h.e = operations.NewExecutor(h.s, st, operations.ExecutorOptions{})
	defer h.e.Close()
	o := h.submit(t, "read", `{"paths":["/3/0/0"]}`)
	st.gets.Store(0)
	ctx, cancel := context.WithTimeout(h.ctx, 500*time.Millisecond)
	defer cancel()
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() {
			if got, err := h.e.Wait(ctx, "t", o.ID); err == nil || got.Status != operations.Queued {
				t.Errorf("wait = %+v, %v", got, err)
			}
		})
	}
	wg.Wait()
	if got := st.gets.Load(); got > 300 {
		t.Errorf("%d lookups for 10 waits of 500 ms, want at most 300", got)
	}
}
