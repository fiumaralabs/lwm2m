package apiv1

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/internal/id"
	"github.com/fiumaralabs/lwm2m/operations"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store"
	"github.com/fiumaralabs/lwm2m/store/memory"
)

type initiallyMissingOperation struct {
	operations.Operations
	seen bool
}

func (s *initiallyMissingOperation) Get(ctx context.Context, tenant, id string) (operations.Operation, error) {
	if !s.seen {
		s.seen = true
		return operations.Operation{}, store.ErrNotFound
	}
	return s.Operations.Get(ctx, tenant, id)
}

func TestJobRunnerAdoptsExistingOperationBeforeRejection(t *testing.T) {
	for _, scenario := range []string{"offline", "quota", "offline-race", "quota-race"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := context.Background()
			srv := server.New(server.Config{})
			defer srv.Close()
			ops := memory.NewOperations()
			ex := operations.NewExecutor(srv, ops, operations.ExecutorOptions{})
			defer ex.Close()
			jobs := NewMemoryJobStore()
			runner := JobRunner{Jobs: jobs, Executor: ex, Operations: ops}
			if strings.HasSuffix(scenario, "-race") {
				runner.Operations = &initiallyMissingOperation{Operations: ops}
			}
			keys := deviceKeys()
			keys.entries["platform"] = credential{hash: sha256.Sum256([]byte("lwm_platform_test")), scopes: ",platform,", tenant: "default"}
			h := New(Options{Keys: keys, Server: srv, Executor: ex, Jobs: jobs, JobRunner: &runner})
			if strings.HasPrefix(scenario, "quota") {
				if w := keyRequest(h, "PATCH", "/v1/tenants/default", "lwm_platform_test", `{"limits":{"operationsPerMinute":1}}`); w.Code != 200 {
					t.Fatal(w.Code, w.Body)
				}
			}
			created := time.Now().UTC()
			action := `{"type":"read","paths":["/3/0/0"]}`
			if strings.HasPrefix(scenario, "offline") {
				action = `{"type":"read","paths":["/3/0/0"],"whenOffline":"reject"}`
			}
			job := Job{ID: "job", CreatedAt: created, Target: JobTarget{Devices: []string{"dev"}}, Action: JobAction{Operation: []byte(action)}, Rollout: JobRollout{MaxConcurrent: 1}, TTLSeconds: 60}
			if err := jobs.Create("default", job); err != nil {
				t.Fatal(err)
			}
			if _, err := jobs.StartJob("default", "job", []string{"dev"}, created); err != nil {
				t.Fatal(err)
			}
			identity, _ := json.Marshal([]any{"job", "dev", 0})
			op := operations.New("default", "dev", "read", []byte(`{"paths":["/3/0/0"]}`), nil, created)
			op.ID = id.Deterministic("op", created, identity)
			if err := ops.Create(ctx, "default", op); err != nil {
				t.Fatal(err)
			}
			if err := runner.Tick(ctx); err != nil {
				t.Fatal(err)
			}
			task := jobs.ListTasks("default", "job", "")[0]
			if task.Status != "running" || task.Operation != op.ID {
				t.Fatalf("expected existing operation %s adopted, got %+v", op.ID, task)
			}
			all, _, err := ops.List(ctx, "default", operations.ListFilter{}, "", 10)
			if err != nil || len(all) != 1 {
				t.Fatalf("operations: %d, %v", len(all), err)
			}
		})
	}
}
