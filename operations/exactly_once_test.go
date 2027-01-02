package operations_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/operations"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

// faultyStore loses the answers of random calls while faulty is set: the change
// is not made, made, or made later.
type faultyStore struct {
	operations.Operations
	faulty atomic.Bool
	late   atomic.Int64 // changes still to come
}

func (s *faultyStore) change(ctx context.Context, commit func(context.Context) error) error {
	time.Sleep(rand.N(500 * time.Microsecond))
	if !s.faulty.Load() {
		return commit(ctx)
	}
	switch rand.N(8) {
	case 0:
		return errNoAnswer
	case 1:
		_ = commit(context.Background())
		return errNoAnswer
	case 2:
		s.late.Add(1)
		time.AfterFunc(rand.N(100*time.Millisecond), func() {
			_ = commit(context.Background())
			s.late.Add(-1)
		})
		return errNoAnswer
	}
	return commit(ctx)
}

func (s *faultyStore) read() error {
	time.Sleep(rand.N(500 * time.Microsecond))
	if s.faulty.Load() && rand.N(10) == 0 {
		return errNoAnswer
	}
	return nil
}

func (s *faultyStore) Create(ctx context.Context, tenant string, o operations.Operation) error {
	return s.change(ctx, func(ctx context.Context) error { return s.Operations.Create(ctx, tenant, o) })
}

func (s *faultyStore) Update(ctx context.Context, tenant, id string, from operations.Status, c operations.Change) error {
	return s.change(ctx, func(ctx context.Context) error { return s.Operations.Update(ctx, tenant, id, from, c) })
}

func (s *faultyStore) Pending(ctx context.Context, tenant, device string) ([]operations.Operation, error) {
	if err := s.read(); err != nil {
		return nil, err
	}
	return s.Operations.Pending(ctx, tenant, device)
}

func (s *faultyStore) Get(ctx context.Context, tenant, id string) (operations.Operation, error) {
	if err := s.read(); err != nil {
		return operations.Operation{}, err
	}
	return s.Operations.Get(ctx, tenant, id)
}

func (s *faultyStore) Unfinished(ctx context.Context) ([]operations.Operation, error) {
	return s.Operations.(operations.Recoverer).Unfinished(ctx)
}

// With random lost answers, concurrent retries of each operation, device
// messages and optionally a restart, every stored operation ends, and none
// reaches the device twice.
func TestLostAnswersNeverSendTwice(t *testing.T) {
	for _, restart := range []bool{false, true} {
		t.Run(fmt.Sprintf("restart=%v", restart), func(t *testing.T) {
			const workers, each = 8, 8
			opts := operations.ExecutorOptions{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
			h := setup(t, opts)
			h.e.Close()
			st := &faultyStore{Operations: h.st}
			var current atomic.Pointer[operations.Executor]
			h.e = nil // The harness passes no events on; the test does.
			current.Store(operations.NewExecutor(h.s, st, opts))
			t.Cleanup(func() { current.Load().Close() })
			c := h.register(t)
			var mu sync.Mutex
			sent := map[string]int{}
			c.SetOverride(func(r testclient.Request) (codes.Code, *lwm2m.ContentFormat, []byte, bool) {
				mu.Lock()
				sent[string(r.Body)]++
				mu.Unlock()
				return 0, nil, nil, false
			})
			reg, _ := h.s.Store().ByEndpoint("dev")
			st.faulty.Store(true)

			ctx := context.Background()
			stop := make(chan struct{})
			var messages, submits sync.WaitGroup
			for range 3 {
				messages.Go(func() {
					for {
						select {
						case <-stop:
							return
						case <-time.After(rand.N(3 * time.Millisecond)):
							current.Load().HandleQueued(reg)
						}
					}
				})
			}
			var ids sync.Map
			for range workers {
				submits.Go(func() {
					for range each {
						ttl, offline := 3600, "queue"
						switch rand.N(6) {
						case 0:
							ttl = 0
						case 1:
							ttl = 1
						case 2:
							offline = "reject"
						}
						o := operations.New("t", "dev", "execute", nil, &ttl, time.Now())
						o.WhenOffline = offline
						o.Request, _ = json.Marshal(map[string]string{"path": "/3/0/4", "arguments": "0='" + o.ID + "'"})
						ids.Store(o.ID, true)
						var retries sync.WaitGroup
						for range 2 { // As an API client and a job tick that retry.
							retries.Go(func() {
								for range 4 {
									e := current.Load()
									if got, err := st.Get(ctx, "t", o.ID); err == nil {
										e.Resume(ctx, "t", got)
									} else {
										_, _ = e.Submit(ctx, "t", o)
									}
									time.Sleep(rand.N(5 * time.Millisecond))
								}
							})
						}
						retries.Wait()
					}
				})
			}
			if restart {
				time.Sleep(50 * time.Millisecond)
				_ = current.Load().Close()
				next := operations.NewExecutor(h.s, st, opts)
				_ = next.Start(ctx)
				current.Store(next)
			}
			submits.Wait()
			close(stop)
			messages.Wait()
			st.faulty.Store(false)

			stored := 0
			deadline := time.Now().Add(20 * time.Second)
			ids.Range(func(id, _ any) bool {
				for {
					o, err := h.st.Get(ctx, "t", id.(string))
					if err != nil && st.late.Load() == 0 {
						return true // Never stored.
					}
					if err == nil && o.Status != operations.Queued && o.Status != operations.Sent {
						stored++
						return true
					}
					if time.Now().After(deadline) {
						t.Errorf("operation stays %s (ttl %d, %s): %v", o.Status, o.TTLSeconds, o.WhenOffline, err)
						return true
					}
					time.Sleep(time.Millisecond)
				}
			})
			mu.Lock()
			defer mu.Unlock()
			for args, n := range sent {
				if n > 1 {
					t.Errorf("%s sent %d times", args, n)
				}
			}
			if stored < workers*each/2 || len(sent) < workers*each/4 {
				t.Errorf("only %d operations stored and %d sent", stored, len(sent))
			}
		})
	}
}
