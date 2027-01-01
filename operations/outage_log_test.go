package operations_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/operations"
	"github.com/fiumaralabs/lwm2m/server"
)

// logLines collects log lines and can be read while they are written.
type logLines struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *logLines) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *logLines) all() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Split(strings.TrimSuffix(l.buf.String(), "\n"), "\n")
}

// Results that wait for the store are logged together, not at each attempt,
// and once more if they are lost at shutdown.
func TestWaitingResultsLogIsBounded(t *testing.T) {
	const results = 20
	var logs logLines
	var ahead, attempts atomic.Int64
	h, st := lossySetup(t, operations.ExecutorOptions{
		Logger: slog.New(slog.NewTextHandler(&logs, nil)),
		Now:    func() time.Time { return time.Now().Add(time.Duration(ahead.Load())) },
	})
	st.update = func(c operations.Change, commit func() error) error {
		if c.Status != operations.Succeeded {
			return commit()
		}
		attempts.Add(1)
		return errNoAnswer
	}
	waitAttempts := func(n int64) {
		t.Helper()
		for deadline := time.Now().Add(20 * time.Second); attempts.Load() < n; time.Sleep(5 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("%d attempts, want %d", attempts.Load(), n)
			}
		}
	}
	h.register(t)
	var ops []operations.Operation
	for range results {
		ops = append(ops, h.submit(t, "read", `{"paths":["/3/0/0"]}`))
	}
	for _, o := range ops {
		h.stored(t, o, operations.Sent)
	}
	waitAttempts(5 * results)
	if got := logs.all(); len(got) != 1 || !strings.Contains(got[0], errNoAnswer.Error()) {
		t.Fatalf("%d lines after %d attempts, want 1 with the error:\n%s", len(got), attempts.Load(), strings.Join(got, "\n"))
	}

	ahead.Store(int64(31 * time.Second))
	waitAttempts(attempts.Load() + 2*results)
	got := logs.all()
	if len(got) != 2 || !strings.Contains(got[1], fmt.Sprintf("results=%d ", results)) || !strings.Contains(got[1], "oldest=3") {
		t.Fatalf("want a second line with %d results, the oldest over 30 s:\n%s", results, strings.Join(got, "\n"))
	}

	h.e.Close()
	h.e.Close()
	got = logs.all()
	if len(got) != 3 || !strings.Contains(got[2], "lost") || !strings.Contains(got[2], fmt.Sprintf("results=%d", results)) {
		t.Errorf("want one line about %d lost results at shutdown:\n%s", results, strings.Join(got, "\n"))
	}
}

// Devices whose operations are tried again do not log each attempt either.
func TestStoreRetriesLogIsBounded(t *testing.T) {
	const devices = 20
	var logs logLines
	var down atomic.Bool
	var failures atomic.Int64
	h, st := lossySetup(t, operations.ExecutorOptions{Logger: slog.New(slog.NewTextHandler(&logs, nil))})
	st.pending = func() error {
		if !down.Load() {
			return nil
		}
		failures.Add(1)
		return errNoAnswer
	}
	for i := range devices {
		o := operations.New("t", fmt.Sprint(i), "read", json.RawMessage(`{"paths":["/3/0/0"]}`), nil, time.Now())
		if _, err := h.e.Submit(h.ctx, "t", o); err != nil {
			t.Fatal(err)
		}
	}
	down.Store(true)
	for i := range devices {
		h.e.HandleQueued(&server.Registration{Endpoint: fmt.Sprint(i)})
	}
	for deadline := time.Now().Add(20 * time.Second); failures.Load() < 5*devices; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%d failures, want %d", failures.Load(), 5*devices)
		}
	}
	// One for each message of a device, and one for all retries.
	if got := logs.all(); len(got) != devices+1 {
		t.Errorf("%d lines after %d failures, want %d:\n%s", len(got), failures.Load(), devices+1, strings.Join(got, "\n"))
	}
}
