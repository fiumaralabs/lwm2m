package operations_test

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/operations"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

var errNoAnswer = errors.New("store: no answer")

// lossyStore fails calls as its hooks say. A hook gets the call that reaches
// the store, so it can lose the answer of a change that was made.
type lossyStore struct {
	operations.Operations
	create  func(commit func() error) error
	update  func(c operations.Change, commit func() error) error
	pending func() error
}

func (s *lossyStore) Pending(ctx context.Context, tenant, device string) ([]operations.Operation, error) {
	if s.pending != nil {
		if err := s.pending(); err != nil {
			return nil, err
		}
	}
	return s.Operations.Pending(ctx, tenant, device)
}

func (s *lossyStore) Create(ctx context.Context, tenant string, o operations.Operation) error {
	commit := func() error { return s.Operations.Create(context.Background(), tenant, o) }
	if s.create == nil {
		return commit()
	}
	return s.create(commit)
}

func (s *lossyStore) Update(ctx context.Context, tenant, id string, from operations.Status, c operations.Change) error {
	commit := func() error { return s.Operations.Update(ctx, tenant, id, from, c) }
	if s.update == nil {
		return commit()
	}
	return s.update(c, commit)
}

// lossySetup runs an executor on a lossyStore.
func lossySetup(t *testing.T, opts operations.ExecutorOptions) (*harness, *lossyStore) {
	t.Helper()
	h := setup(t, opts)
	h.e.Close()
	st := &lossyStore{Operations: h.st}
	h.e = operations.NewExecutor(h.s, st, opts)
	t.Cleanup(func() { h.e.Close() })
	return h, st
}

// stored waits for a status in the store. Unlike Wait it never expires o.
func (h *harness) stored(t *testing.T, o operations.Operation, want operations.Status) operations.Operation {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		got, err := h.st.Get(context.Background(), "t", o.ID)
		if err == nil && got.Status == want {
			return got
		}
		if time.Now().After(deadline) {
			t.Fatalf("stored operation = %+v, %v; want %s", got, err, want)
		}
	}
}

func readOperation(ttl *int, whenOffline string) operations.Operation {
	o := operations.New("t", "dev", "read", json.RawMessage(`{"paths":["/3/0/0"]}`), ttl, time.Now())
	o.WhenOffline = whenOffline
	return o
}

// A create whose answer is lost can be stored, at once or a while later. The
// operation must then end as if the answer had arrived, without another
// operation or a message from the device.
func TestLostCreateAnswer(t *testing.T) {
	zero, one := 0, 1
	for _, tc := range []struct {
		name        string
		ttl         *int
		whenOffline string
		offline     bool
		want        operations.Status
		requests    int
	}{
		{"queue", nil, "queue", false, operations.Succeeded, 1},
		{"reject", nil, "reject", false, operations.Succeeded, 1},
		{"zero TTL", &zero, "queue", false, operations.Expired, 0},
		{"TTL", &one, "queue", true, operations.Expired, 0},
	} {
		for _, late := range []time.Duration{0, 300 * time.Millisecond} {
			t.Run(tc.name+" "+late.String(), func(t *testing.T) {
				h, st := lossySetup(t, operations.ExecutorOptions{})
				var c *testclient.Client
				if !tc.offline {
					c = h.register(t)
				}
				st.create = func(commit func() error) error {
					if late == 0 {
						_ = commit()
					} else {
						time.AfterFunc(late, func() { _ = commit() })
					}
					return errNoAnswer
				}
				o := readOperation(tc.ttl, tc.whenOffline)
				if _, err := h.e.Submit(h.ctx, "t", o); !errors.Is(err, errNoAnswer) {
					t.Fatalf("submit = %v, want the store's error", err)
				}
				h.stored(t, o, tc.want)
				if c != nil && len(c.Requests()) != tc.requests {
					t.Errorf("%d requests, want %d", len(c.Requests()), tc.requests)
				}
			})
		}
	}
}

// The device's next message loads an operation whose create got no answer.
func TestLostCreateAnswerSentOnRegister(t *testing.T) {
	h, st := lossySetup(t, operations.ExecutorOptions{})
	st.create = func(commit func() error) error { _ = commit(); return errNoAnswer }
	o := readOperation(nil, "queue")
	if _, err := h.e.Submit(h.ctx, "t", o); err == nil {
		t.Fatal("the create did not fail")
	}
	c := h.register(t)
	h.stored(t, o, operations.Succeeded)
	if len(c.Requests()) != 1 {
		t.Errorf("%d requests, want 1", len(c.Requests()))
	}
}

// A create that never reached the store is forgotten after a while.
func TestFailedCreateIsForgotten(t *testing.T) {
	var ahead atomic.Int64
	h, st := lossySetup(t, operations.ExecutorOptions{Now: func() time.Time { return time.Now().Add(time.Duration(ahead.Load())) }})
	h.register(t)
	st.create = func(func() error) error { return errNoAnswer }
	if _, err := h.e.Submit(h.ctx, "t", readOperation(nil, "reject")); err == nil {
		t.Fatal("the create did not fail")
	}
	if operations.SessionCount(h.e) != 1 {
		t.Fatal("the operation can be stored, but its registration is not known")
	}
	ahead.Store(int64(2 * time.Hour))
	r, _ := h.s.Store().ByEndpoint("dev")
	h.e.HandleQueued(r)
	if got := operations.SessionCount(h.e); got != 0 {
		t.Errorf("%d operations kept, want 0", got)
	}
}

// The answer of a device is stored once the store works again.
func TestResultSurvivesStoreOutage(t *testing.T) {
	for _, committed := range []bool{false, true} {
		name := "not stored"
		if committed {
			name = "stored without an answer"
		}
		t.Run(name, func(t *testing.T) {
			var ended atomic.Int64
			h, st := lossySetup(t, operations.ExecutorOptions{OnTerminal: func(string, operations.Status) { ended.Add(1) }})
			c := h.register(t)
			var failures atomic.Int64
			st.update = func(c operations.Change, commit func() error) error {
				if c.Status != operations.Succeeded || failures.Add(1) > 3 {
					return commit()
				}
				if committed {
					_ = commit()
				}
				return errNoAnswer
			}
			first, next := h.submit(t, "read", `{"paths":["/3/0/0"]}`), h.submit(t, "read", `{"paths":["/1/0/1"]}`)
			got := h.stored(t, first, operations.Succeeded)
			if len(got.Result) == 0 {
				t.Error("no result")
			}
			h.stored(t, next, operations.Succeeded)
			for deadline := time.Now().Add(time.Second); ended.Load() < 2 && time.Now().Before(deadline); {
				time.Sleep(time.Millisecond)
			}
			if len(c.Requests()) != 2 || ended.Load() != 2 {
				t.Errorf("%d requests and %d reported ends, want 2 and 2", len(c.Requests()), ended.Load())
			}
		})
	}
}

// A result that waits for the store holds up nothing but its own device, and
// Close does not wait for the store.
func TestResultWaitsWithoutBlockingOthers(t *testing.T) {
	h, st := lossySetup(t, operations.ExecutorOptions{})
	h.register(t)
	entered := make(chan struct{})
	var once sync.Once
	stop := make(chan struct{})
	t.Cleanup(func() { close(stop) })
	st.update = func(c operations.Change, commit func() error) error {
		if c.Status != operations.Succeeded {
			return commit()
		}
		once.Do(func() { close(entered) })
		select {
		case <-stop:
		case <-time.After(200 * time.Millisecond):
		}
		return errNoAnswer
	}
	o := h.submit(t, "read", `{"paths":["/3/0/0"]}`)
	<-entered
	start := time.Now()
	for range 5 {
		other := operations.New("t", "other", "read", o.Request, nil, time.Now())
		if _, err := h.e.Submit(h.ctx, "t", other); err != nil {
			t.Fatal(err)
		}
	}
	if took := time.Since(start); took > 150*time.Millisecond {
		t.Errorf("operations of another device took %v", took)
	}
	start = time.Now()
	h.e.Close()
	if took := time.Since(start); took > time.Second {
		t.Errorf("Close took %v", took)
	}
	h.stored(t, o, operations.Sent) // The next start ends it as timeout.
}

// When the answer to queued -> sent is lost, nothing was sent and nobody will
// send it. The operation must end, and the next one must go out.
func TestLostClaimAnswer(t *testing.T) {
	h, st := lossySetup(t, operations.ExecutorOptions{})
	c := h.register(t)
	var lost atomic.Bool
	st.update = func(c operations.Change, commit func() error) error {
		err := commit()
		if c.Status == operations.Sent && lost.CompareAndSwap(false, true) {
			return errNoAnswer
		}
		return err
	}
	o := readOperation(nil, "queue")
	_, _ = h.e.Submit(h.ctx, "t", o)
	if got := h.stored(t, o, operations.Timeout); got.Error == nil || got.Error.Code != "timeout" {
		t.Errorf("error = %+v", got.Error)
	}
	h.stored(t, h.submit(t, "read", `{"paths":["/1/0/1"]}`), operations.Succeeded)
	if len(c.Requests()) != 1 {
		t.Errorf("%d requests, want 1", len(c.Requests()))
	}
}

// A retry with the same ID that waits while the answer to queued -> sent is
// lost then finds the operation stored. It must still end.
func TestRetryAfterLostClaimAnswer(t *testing.T) {
	h, st := lossySetup(t, operations.ExecutorOptions{})
	claimed, retried := make(chan struct{}), make(chan struct{})
	st.create = func(commit func() error) error {
		if err := commit(); err != nil {
			return err
		}
		return errNoAnswer
	}
	st.update = func(c operations.Change, commit func() error) error {
		err := commit()
		if c.Status == operations.Sent {
			close(claimed)
			return errNoAnswer
		}
		return err
	}
	st.pending = func() error {
		select {
		case <-claimed:
			<-retried // The retry comes before the executor looks again.
		default:
		}
		return nil
	}
	c := h.register(t)
	o := readOperation(nil, "queue")
	if _, err := h.e.Submit(h.ctx, "t", o); !errors.Is(err, errNoAnswer) {
		t.Fatalf("submit = %v, want the store's error", err)
	}
	select {
	case <-claimed:
	case <-time.After(5 * time.Second):
		t.Fatal("the stored operation was not found")
	}
	_, err := h.e.Submit(h.ctx, "t", o)
	close(retried)
	if !errors.Is(err, store.ErrExists) {
		t.Errorf("retry = %v, want %v", err, store.ErrExists)
	}
	h.stored(t, o, operations.Timeout)
	if len(c.Requests()) != 0 {
		t.Errorf("%d requests, want 0", len(c.Requests()))
	}
}

// Start ends operations that were sent before a restart, also when the store
// fails at first.
func TestRecoverySentStoreFailure(t *testing.T) {
	h := setup(t, operations.ExecutorOptions{})
	o := readOperation(nil, "queue")
	if err := h.st.Create(h.ctx, "t", o); err != nil {
		t.Fatal(err)
	}
	if err := h.st.Update(h.ctx, "t", o.ID, operations.Queued, operations.Change{Status: operations.Sent, At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	o.Status = operations.Sent
	st := &failingStore{Operations: h.st, updateFailure: operations.Timeout}
	e := operations.NewExecutor(h.s, &recoveryStore{Operations: st, rows: []operations.Operation{o}}, operations.ExecutorOptions{})
	defer e.Close()
	if err := e.Start(h.ctx); err == nil {
		t.Fatal("missing recovery error")
	}
	h.stored(t, o, operations.Timeout)
}

// The store can still mark an operation as sent for the process that ran before
// a restart, after Start found it queued. Nobody sends it, so it must end.
func TestRecoveryLateClaim(t *testing.T) {
	for _, at := range []string{"before the search", "before the claim"} {
		t.Run(at, func(t *testing.T) {
			h, st := lossySetup(t, operations.ExecutorOptions{})
			c := h.register(t)
			o := readOperation(nil, "queue")
			if err := h.st.Create(h.ctx, "t", o); err != nil {
				t.Fatal(err)
			}
			var once sync.Once
			late := func() {
				once.Do(func() {
					_ = h.st.Update(context.Background(), "t", o.ID, operations.Queued, operations.Change{Status: operations.Sent, At: time.Now()})
				})
			}
			if at == "before the search" {
				st.pending = func() error { late(); return nil }
			}
			st.update = func(c operations.Change, commit func() error) error { late(); return commit() }
			e := operations.NewExecutor(h.s, &recoveryStore{Operations: st, rows: []operations.Operation{o}}, operations.ExecutorOptions{})
			defer e.Close()
			_ = e.Start(h.ctx)
			h.stored(t, o, operations.Timeout)
			if len(c.Requests()) != 0 {
				t.Errorf("%d requests, want 0", len(c.Requests()))
			}
		})
	}
}

// A failed registration lookup says nothing about the request.
func TestSubmitFormatRegistrationOutage(t *testing.T) {
	st := server.NewMemoryStore()
	regs := &failingRegistrations{Store: st, CheckedStore: server.Checked(st)}
	h := setup(t, operations.ExecutorOptions{}, func(c *server.Config) { c.Store = regs })
	h.register(t, testclient.Config{Version: "1.1"})
	o := operations.New("t", "dev", "write", json.RawMessage(`{"values":[{"path":"/1/0/1","type":"integer","value":23}]}`), nil, time.Now())
	o.Format = "senml-cbor"
	regs.down.Store(true)
	_, err := h.e.Submit(h.ctx, "t", o)
	regs.down.Store(false)
	if !errors.Is(err, server.ErrRegistrationUnavailable) || errors.Is(err, server.ErrBadRequest) || errors.Is(err, operations.ErrInvalid) {
		t.Errorf("submit = %v, want the lookup error", err)
	}
	if _, err := h.e.Submit(h.ctx, "t", o); err != nil {
		t.Fatal(err)
	}
	h.stored(t, o, operations.Succeeded)
}

// Devices whose lookups time out are retried without holding up others.
func TestRetriesDoNotBlockOthers(t *testing.T) {
	const limit = 100 * time.Millisecond
	h := setup(t, operations.ExecutorOptions{})
	h.e.Close()
	st := &slowPending{Operations: h.st, limit: limit}
	h.e = operations.NewExecutor(h.s, st, operations.ExecutorOptions{})
	defer h.e.Close()
	var o operations.Operation
	for i := range 20 {
		o = operations.New("t", string(rune('a'+i)), "read", json.RawMessage(`{"paths":["/3/0/0"]}`), nil, time.Now())
		if _, err := h.e.Submit(h.ctx, "t", o); err != nil {
			t.Fatal(err)
		}
	}
	st.down.Store(true)
	for i := range 20 {
		h.e.HandleQueued(&server.Registration{Endpoint: string(rune('a' + i))})
	}
	for range 5 {
		start := time.Now()
		ctx, cancel := context.WithTimeout(h.ctx, 10*time.Millisecond)
		_, _ = h.e.Wait(ctx, "t", o.ID)
		cancel()
		_, _ = h.e.Cancel(h.ctx, "t", "unknown")
		if took := time.Since(start); took > limit {
			t.Errorf("took %v while retries wait for the store", took)
		}
	}
}

type slowPending struct {
	operations.Operations
	limit time.Duration
	down  atomic.Bool
}

func (s *slowPending) Pending(ctx context.Context, tenant, device string) ([]operations.Operation, error) {
	if s.down.Load() {
		time.Sleep(s.limit)
		return nil, errNoAnswer
	}
	return s.Operations.Pending(ctx, tenant, device)
}

// The value type of a write can come from the model, which needs the
// registration. Without it the operation fails, but not as a bad request.
func TestDeliveryRegistrationOutageIsNotEncodeError(t *testing.T) {
	st := server.NewMemoryStore()
	regs := &failingRegistrations{Store: st, CheckedStore: server.Checked(st)}
	h := setup(t, operations.ExecutorOptions{}, func(c *server.Config) { c.Store = regs })
	h.e.Close()
	lossy := &lossyStore{Operations: h.st, update: func(c operations.Change, commit func() error) error {
		regs.down.Store(c.Status == operations.Sent)
		return commit()
	}}
	h.e = operations.NewExecutor(h.s, lossy, operations.ExecutorOptions{})
	defer h.e.Close()
	c := h.register(t) // After h.e is set: the server reads it for each event.
	c.SetOverride(func(testclient.Request) (codes.Code, *lwm2m.ContentFormat, []byte, bool) { return 0, nil, nil, false })
	o := h.submit(t, "write", `{"path":"/1/0/1","mode":"replace","values":[{"path":"/1/0/1","value":17}]}`)
	if got := h.stored(t, o, operations.Failed); got.Error == nil || got.Error.Code != "transport" {
		t.Errorf("error = %+v, want transport", got.Error)
	}
}
