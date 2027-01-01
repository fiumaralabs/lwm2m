package apiv1

import (
	"context"
	"encoding/json"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/operations"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store/memory"
)

// timingOutOperations answers a number of lookups and then times out, like the
// PostgreSQL store in a silent outage. The last lookups see a sent operation.
type timingOutOperations struct {
	*memory.Operations
	left atomic.Int64
}

func (s *timingOutOperations) Get(ctx context.Context, tenant, id string) (operations.Operation, error) {
	left := s.left.Add(-1)
	if left < 0 {
		return operations.Operation{}, fmt.Errorf("store: no answer: %w", context.DeadlineExceeded)
	}
	o, err := s.Operations.Get(ctx, tenant, id)
	if left < 4 {
		o.Status = operations.Sent
	}
	return o, err
}

// A store that times out during ?wait must not be taken for the end of the
// wait: the answer is the operation as last known, never an empty one.
func TestOperationWaitStoreTimeout(t *testing.T) {
	keys := deviceKeys()
	e := keys.entries["test"]
	e.scopes += "operations:write,"
	keys.entries["test"] = e
	srv := server.New(server.Config{})
	defer srv.Close()
	st := &timingOutOperations{Operations: memory.NewOperations()}
	executor := operations.NewExecutor(srv, st, operations.ExecutorOptions{})
	defer executor.Close()
	h := New(Options{Keys: keys, Server: srv, Executor: executor})
	if w := deviceRequest(h, "POST", "/v1/devices", `{"endpoint":"pump"}`); w.Code != 201 {
		t.Fatal(w.Code, w.Body)
	}
	check := func(method, path, body string, answered int64, code int, status operations.Status) string {
		t.Helper()
		st.left.Store(answered)
		start := time.Now()
		w := deviceRequest(h, method, path, body)
		if took := time.Since(start); took > 10*time.Second {
			t.Errorf("%s answered after %v", method, took)
		}
		if st.left.Load() >= 0 {
			t.Fatalf("%s: the store did not time out", method)
		}
		var op operations.Operation
		if err := json.Unmarshal(w.Body.Bytes(), &op); err != nil {
			t.Fatal(err)
		}
		if w.Code != code || op.ID == "" || op.Status != status || op.Device != "pump" {
			t.Errorf("%s = %d %s; want %d and the %s operation", method, w.Code, w.Body, code, status)
		}
		return w.Header().Get("Location")
	}
	location := check("POST", "/v1/devices/pump/operations?wait=30", `{"type":"read","paths":["/3/0/0"]}`, 12, 202, operations.Sent)
	check("GET", location+"?wait=30", "", 12, 200, operations.Sent)
	// The wait itself reads nothing: only the lookups before it are answered.
	check("POST", "/v1/devices/pump/operations?wait=30", `{"type":"read","paths":["/3/0/0"]}`, 3, 202, operations.Sent)
	check("GET", location+"?wait=30", "", 1, 200, operations.Sent)
}
