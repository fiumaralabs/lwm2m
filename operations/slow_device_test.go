package operations_test

import (
	"context"
	"encoding/json"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/operations"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

// stuckDevice is a store whose calls for the device "slow" hang while stuck is
// set. entered gets the name of each call that hangs.
type stuckDevice struct {
	operations.Operations
	stuck   atomic.Bool
	release chan struct{}
	entered chan string
	ids     sync.Map // operations of the slow device
}

func (s *stuckDevice) wait(call string, slow bool) {
	if slow && s.stuck.Load() {
		s.entered <- call
		<-s.release
	}
}

func (s *stuckDevice) known(id string) bool { _, ok := s.ids.Load(id); return ok }

func (s *stuckDevice) Create(ctx context.Context, tenant string, o operations.Operation) error {
	if o.Device == "slow" {
		s.ids.Store(o.ID, true)
	}
	s.wait("create", o.Device == "slow")
	return s.Operations.Create(ctx, tenant, o)
}

func (s *stuckDevice) Pending(ctx context.Context, tenant, device string) ([]operations.Operation, error) {
	s.wait("pending", device == "slow")
	return s.Operations.Pending(ctx, tenant, device)
}

func (s *stuckDevice) Get(ctx context.Context, tenant, id string) (operations.Operation, error) {
	s.wait("get", s.known(id))
	return s.Operations.Get(ctx, tenant, id)
}

func (s *stuckDevice) Update(ctx context.Context, tenant, id string, from operations.Status, c operations.Change) error {
	s.wait("update", s.known(id))
	return s.Operations.Update(ctx, tenant, id, from, c)
}

// A store call that hangs for one device must not hold up the operations of
// another one, whatever the executor was doing (#1038).
func TestSlowStoreCallDelaysOnlyItsDevice(t *testing.T) {
	read := json.RawMessage(`{"paths":["/3/0/0"]}`)
	slowOp := func() operations.Operation { return operations.New("t", "slow", "read", read, nil, time.Now()) }
	for _, tc := range []struct {
		name string
		call string
		do   func(h *harness, queued operations.Operation)
	}{
		{"submit", "create", func(h *harness, _ operations.Operation) { _, _ = h.e.Submit(context.Background(), "t", slowOp()) }},
		{"device message", "pending", func(h *harness, _ operations.Operation) {
			h.e.HandleQueued(&server.Registration{Endpoint: "slow"})
		}},
		{"end of registration", "pending", func(h *harness, _ operations.Operation) {
			h.e.HandleEvent(server.Deregistered{Registration: &server.Registration{Endpoint: "slow"}})
		}},
		{"resume", "pending", func(h *harness, o operations.Operation) { h.e.Resume(context.Background(), "t", o) }},
		{"cancel", "get", func(h *harness, o operations.Operation) { _, _ = h.e.Cancel(context.Background(), "t", o.ID) }},
		{"wait", "get", func(h *harness, o operations.Operation) { _, _ = h.e.Wait(context.Background(), "t", o.ID) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := setup(t, operations.ExecutorOptions{})
			h.e.Close()
			st := &stuckDevice{Operations: h.st, release: make(chan struct{}), entered: make(chan string, 100)}
			h.e = operations.NewExecutor(h.s, st, operations.ExecutorOptions{})
			h.register(t)
			queued := slowOp()
			if _, err := h.e.Submit(h.ctx, "t", queued); err != nil {
				t.Fatal(err)
			}
			st.stuck.Store(true)
			var wg sync.WaitGroup
			t.Cleanup(func() {
				st.stuck.Store(false)
				close(st.release)
				_, _ = h.e.Cancel(context.Background(), "t", queued.ID) // Ends Wait.
				wg.Wait()
				h.e.Close()
			})
			wg.Go(func() { tc.do(h, queued) })
			if got := <-st.entered; got != tc.call {
				t.Fatalf("the store hangs in %s, want %s", got, tc.call)
			}

			done := make(chan struct{})
			wg.Go(func() {
				defer close(done)
				h.stored(t, h.submit(t, "read", string(read)), operations.Succeeded)
				if o, err := h.e.Wait(h.ctx, "t", h.submit(t, "read", string(read)).ID); err != nil || o.Status != operations.Succeeded {
					t.Errorf("wait = %+v, %v", o, err)
				}
				offline := operations.New("t", "offline", "read", read, nil, time.Now())
				if _, err := h.e.Submit(h.ctx, "t", offline); err != nil {
					t.Error(err)
				}
				if _, err := h.e.Cancel(h.ctx, "t", offline.ID); err != nil {
					t.Error(err)
				}
			})
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				t.Error("operations of other devices wait for the slow one")
			}
		})
	}
}

// Close waits for the store calls in progress, but starts no new ones for
// devices that were waiting for them.
func TestCloseWithSlowStore(t *testing.T) {
	const limit = 200 * time.Millisecond
	h := setup(t, operations.ExecutorOptions{})
	h.e.Close()
	st := &slowPending{Operations: h.st, limit: limit}
	h.e = operations.NewExecutor(h.s, st, operations.ExecutorOptions{})
	for _, device := range []string{"a", "b", "c"} {
		o := operations.New("t", device, "read", json.RawMessage(`{"paths":["/3/0/0"]}`), nil, time.Now())
		if _, err := h.e.Submit(h.ctx, "t", o); err != nil {
			t.Fatal(err)
		}
	}
	st.down.Store(true)
	var wg sync.WaitGroup
	for range 10 {
		for _, device := range []string{"a", "b", "c"} {
			wg.Go(func() { h.e.HandleQueued(&server.Registration{Endpoint: device}) })
		}
	}
	time.Sleep(limit / 4)
	start := time.Now()
	h.e.Close()
	wg.Wait()
	if took := time.Since(start); took > 2*limit {
		t.Errorf("Close took %v with store calls of %v", took, limit)
	}
}

// Ends of operations are reported one at a time, also for several devices.
func TestReportsDoNotOverlap(t *testing.T) {
	const devices = 20
	var running, reports atomic.Int64
	report := func() {
		if running.Add(1) != 1 {
			t.Error("two callbacks at once")
		}
		time.Sleep(time.Millisecond)
		running.Add(-1)
		reports.Add(1)
	}
	h := setup(t, operations.ExecutorOptions{OnTerminal: func(string, operations.Status) { report() }})
	var wg sync.WaitGroup
	for i := range devices {
		wg.Go(func() {
			o := operations.New("t", string(rune('a'+i)), "read", json.RawMessage(`{"paths":["/3/0/0"]}`), nil, time.Now())
			if _, err := h.e.Submit(h.ctx, "t", o); err != nil {
				t.Error(err)
			}
			if _, err := h.e.Cancel(h.ctx, "t", o.ID); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if got := reports.Load(); got != devices {
		t.Errorf("%d reports, want %d", got, devices)
	}
}

// The operations of a device go out one at a time and in order, whatever calls
// the executor at the same time.
func TestConcurrentCallsKeepOrder(t *testing.T) {
	const count = 60
	h := setup(t, operations.ExecutorOptions{})
	c := h.register(t)
	var busy atomic.Bool
	c.SetOverride(func(testclient.Request) (codes.Code, *lwm2m.ContentFormat, []byte, bool) {
		if !busy.CompareAndSwap(false, true) {
			t.Error("two operations at the device at once")
		}
		time.Sleep(time.Millisecond)
		busy.Store(false)
		return 0, nil, nil, false
	})
	r, _ := h.s.Store().ByEndpoint("dev")
	stop := make(chan struct{})
	var wg sync.WaitGroup
	var last atomic.Pointer[operations.Operation]
	for range 4 {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
					h.e.HandleQueued(r)
					if o := last.Load(); o != nil {
						h.e.Resume(context.Background(), "t", *o)
					}
				}
			}
		})
	}
	var want, got []string
	var ops []operations.Operation
	for range count {
		o := operations.New("t", "dev", "execute", nil, nil, time.Now())
		o.Request, _ = json.Marshal(map[string]string{"path": "/3/0/4", "arguments": "0='" + o.ID + "'"})
		if _, err := h.e.Submit(context.Background(), "t", o); err != nil {
			t.Fatal(err)
		}
		last.Store(&o)
		ops, want = append(ops, o), append(want, "0='"+o.ID+"'")
	}
	for _, o := range ops {
		h.stored(t, o, operations.Succeeded)
	}
	close(stop)
	wg.Wait()
	for _, r := range c.Requests() {
		got = append(got, string(r.Body))
	}
	if !slices.Equal(got, want) {
		t.Errorf("the device got %d operations, want %d in order:\n%q\n%q", len(got), len(want), got, want)
	}
}
