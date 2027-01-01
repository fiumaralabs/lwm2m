package apiv1

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/fiumaralabs/lwm2m/operations"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store"
	"github.com/fiumaralabs/lwm2m/store/memory"
)

var errStoreDown = errors.New("store down")

// brokenOperations fails as fail says: before or after an operation is
// created, or with a panic.
type brokenOperations struct {
	*memory.Operations
	fail string
}

func (s *brokenOperations) Create(ctx context.Context, tenant string, o operations.Operation) error {
	switch s.fail {
	case "create":
		return errStoreDown
	case "panic":
		panic(errStoreDown)
	}
	return s.Operations.Create(ctx, tenant, o)
}

func (s *brokenOperations) Pending(ctx context.Context, tenant, device string) ([]operations.Operation, error) {
	if s.fail == "after create" {
		return nil, errStoreDown
	}
	return s.Operations.Pending(ctx, tenant, device)
}

type brokenDevices struct {
	*memory.Devices
	ops *brokenOperations
}

func (d *brokenDevices) Get(tenant, ep string) (store.Device, error) {
	if d.ops.fail == "device lookup" {
		return store.Device{}, errStoreDown
	}
	return d.Devices.Get(tenant, ep)
}

// A failure of the store is not the outcome of an operation create: a retry
// with the same key runs again, and still creates at most one operation.
func TestOperationReplayAfterStoreFailure(t *testing.T) {
	for _, fail := range []string{"device lookup", "create", "after create", "panic"} {
		t.Run(fail, func(t *testing.T) {
			keys := deviceKeys()
			e := keys.entries["test"]
			e.scopes += "operations:write,"
			keys.entries["test"] = e
			srv := server.New(server.Config{})
			defer srv.Close()
			st := &brokenOperations{Operations: memory.NewOperations()}
			executor := operations.NewExecutor(srv, st, operations.ExecutorOptions{})
			defer executor.Close()
			h := New(Options{Keys: keys, Server: srv, Executor: executor, Devices: &brokenDevices{&memory.Devices{}, st}})
			if w := deviceRequest(h, "POST", "/v1/devices", `{"endpoint":"pump"}`); w.Code != 201 {
				t.Fatal(w.Code, w.Body)
			}
			create := func() (w *httptest.ResponseRecorder) {
				r := httptest.NewRequest("POST", "/v1/devices/pump/operations", strings.NewReader(`{"type":"execute","path":"/3/0/4"}`))
				ctx, cancel := context.WithCancel(r.Context())
				defer cancel()
				r = r.WithContext(ctx)
				r.Header.Set("Authorization", "Bearer lwm_test_secret")
				r.Header.Set("Idempotency-Key", "key")
				w = httptest.NewRecorder()
				defer func() {
					if recover() != nil { // lwm2md answers 503.
						w.Code = http.StatusServiceUnavailable
					}
				}()
				h.ServeHTTP(w, r)
				return w
			}
			st.fail = fail
			if w := create(); w.Code < 500 {
				t.Fatalf("create with a failing store = %d %s, want 5xx", w.Code, w.Body)
			}
			st.fail = ""
			var id string
			for i := range 2 {
				w := create()
				var op operations.Operation
				if err := json.Unmarshal(w.Body.Bytes(), &op); err != nil || w.Code != 202 || op.ID == "" || w.Header().Get("Location") != "/v1/operations/"+op.ID {
					t.Fatalf("retry %d = %d %s, want 202", i, w.Code, w.Body)
				}
				if id != "" && op.ID != id {
					t.Errorf("retries returned operations %s and %s", id, op.ID)
				}
				id = op.ID
			}
			ops, _, err := st.List(context.Background(), "default", operations.ListFilter{}, "", 10)
			if err != nil || len(ops) != 1 {
				t.Errorf("%d operations, %v; want 1", len(ops), err)
			}
		})
	}
}
