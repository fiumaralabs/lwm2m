package operations_test

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/operations"
)

// A store that answers reads but refuses to mark operations as sent, such as a
// PostgreSQL server that became read-only, is tried ever less often, without a
// log line per attempt (#1053).
func TestRefusedClaimsBackOff(t *testing.T) {
	const devices = 10
	var logs logLines
	var refuse atomic.Bool
	var attempts atomic.Int64
	h, st := lossySetup(t, operations.ExecutorOptions{Logger: slog.New(slog.NewTextHandler(&logs, nil))})
	st.update = func(c operations.Change, commit func() error) error {
		if c.Status == operations.Sent && refuse.Load() {
			attempts.Add(1)
			return errNoAnswer
		}
		return commit()
	}
	c := h.register(t)
	refuse.Store(true)
	var ops []operations.Operation
	for i := range devices { // The executor keeps the devices of each tenant apart.
		tenant := fmt.Sprint("t", i)
		o := operations.New(tenant, "dev", "read", json.RawMessage(`{"paths":["/3/0/0"]}`), nil, time.Now())
		_, _ = h.e.Submit(h.ctx, tenant, o)
		ops = append(ops, o)
	}
	time.Sleep(1500 * time.Millisecond)
	// Waits of 50 ms, 100 ms and so on, each at least half of that, leave room
	// for 6 attempts. Without back-off there are about 28.
	if got := attempts.Load(); got < 3*devices || got > 8*devices {
		t.Errorf("%d attempts for %d devices in 1.5 s, want 3 to 8 each", got, devices)
	}
	if got := logs.all(); len(got) != 1 || !strings.Contains(got[0], errNoAnswer.Error()) {
		t.Errorf("%d log lines, want 1 with the error:\n%s", len(got), strings.Join(got, "\n"))
	}

	refuse.Store(false)
	for _, o := range ops {
		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
			got, err := h.st.Get(t.Context(), o.Tenant, o.ID)
			if err == nil && got.Status == operations.Succeeded {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("after the outage: %+v, %v", got, err)
			}
		}
	}
	if got := len(c.Requests()); got != devices {
		t.Errorf("%d requests, want %d", got, devices)
	}

	// The next outage starts again with short waits.
	refuse.Store(true)
	attempts.Store(0)
	o := operations.New("t0", "dev", "read", json.RawMessage(`{"paths":["/3/0/0"]}`), nil, time.Now())
	_, _ = h.e.Submit(t.Context(), "t0", o)
	time.Sleep(400 * time.Millisecond)
	if got := attempts.Load(); got < 3 {
		t.Errorf("%d attempts in the first 400 ms of a new outage, want at least 3", got)
	}
}
