package apiv1_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"sync"
	"testing"
	"time"

	. "github.com/fiumaralabs/lwm2m/apiv1"
	"github.com/fiumaralabs/lwm2m/internal/id"
	"github.com/fiumaralabs/lwm2m/operations"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store/memory"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
)

func TestConcurrentJobOperationFence(t *testing.T) {
	for _, backend := range []string{"memory", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			ctx := context.Background()
			var ops operations.Operations
			if backend == "memory" {
				ops = memory.NewOperations()
			} else {
				db, err := sqlite.Open(filepath.Join(t.TempDir(), "operations.db"))
				if err != nil {
					t.Fatal(err)
				}
				defer db.Close()
				ops = db.Operations()
			}
			srv := server.New(server.Config{})
			defer srv.Close()
			var wg sync.WaitGroup
			ready := make(chan struct{}, 2)
			start := make(chan struct{})
			tasks := make([]JobTask, 2)
			errs := make([]error, 2)
			created := time.UnixMilli(1700000000123).UTC()
			for i := range tasks {
				ex := operations.NewExecutor(srv, ops, operations.ExecutorOptions{})
				defer ex.Close()
				jobs := NewMemoryJobStore()
				job := Job{ID: "job", CreatedAt: created, Target: JobTarget{Devices: []string{"dev"}}, Action: JobAction{Operation: []byte(`{"type":"read","paths":["/3/0/0"]}`)}, Rollout: JobRollout{MaxConcurrent: 1}, TTLSeconds: 60}
				if err := jobs.Create("tenant", job); err != nil {
					t.Fatal(err)
				}
				if _, err := jobs.StartJob("tenant", "job", []string{"dev"}, time.Now()); err != nil {
					t.Fatal(err)
				}
				r := JobRunner{ServerTenant: "tenant", Jobs: &barrierJobs{JobStore: jobs, ready: ready, start: start}, Operations: ops, Executor: ex}
				New(Options{JobRunner: &r, Jobs: r.Jobs, Server: srv, Executor: ex, ServerTenant: "tenant"})
				wg.Add(1)
				go func(i int) {
					defer wg.Done()
					errs[i] = r.Tick(ctx)
					tasks[i] = jobs.ListTasks("tenant", "job", "")[0]
				}(i)
			}
			<-ready
			<-ready
			close(start)
			wg.Wait()
			for i, err := range errs {
				if err != nil {
					t.Errorf("runner %d: %v", i, err)
				}
			}
			if tasks[0].Status != "running" || tasks[1].Status != "running" || tasks[0].Operation == "" || tasks[0].Operation != tasks[1].Operation {
				t.Errorf("tasks: %+v", tasks)
			}
			identity, _ := json.Marshal([]any{"job", "dev", tasks[0].Step})
			if want := id.Deterministic("op", created, identity); tasks[0].Operation != want {
				t.Errorf("operation ID = %q, want %q", tasks[0].Operation, want)
			}
			stored, _, err := ops.List(ctx, "tenant", operations.ListFilter{}, "", 10)
			if err != nil {
				t.Fatal(err)
			}
			if len(stored) != 1 {
				t.Errorf("stored %d operations, want 1", len(stored))
			}
		})
	}
}

type barrierJobs struct {
	JobStore
	ready chan struct{}
	start chan struct{}
}

func (j *barrierJobs) ClaimTasks(tenant, id string) ([]JobTask, error) {
	tasks, err := j.JobStore.(interface {
		ClaimTasks(string, string) ([]JobTask, error)
	}).ClaimTasks(tenant, id)
	j.ready <- struct{}{}
	<-j.start
	return tasks, err
}
