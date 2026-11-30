package sqlite_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/apiv1"
	"github.com/fiumaralabs/lwm2m/operations"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
)

func TestJobRunnerCrashRestartRecoversClaimsExactlyOnce(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "jobs.db")
	db, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	job := apiv1.Job{ID: "job", Target: apiv1.JobTarget{Devices: []string{"orphan", "missing", "recorded"}}, Action: apiv1.JobAction{Operation: []byte(`{"type":"read","paths":["/3/0/0"]}`)}, Rollout: apiv1.JobRollout{MaxConcurrent: 3}, TTLSeconds: 60}
	if err := db.Jobs().Create("tenant", job); err != nil {
		t.Fatal(err)
	}
	if ok, err := db.Jobs().StartJob("tenant", job.ID, job.Target.Devices, time.Now()); !ok || err != nil {
		t.Fatalf("start: %v %v", ok, err)
	}
	claims, err := db.Jobs().ClaimTasks("tenant", job.ID)
	if err != nil || len(claims) != 3 {
		t.Fatalf("claim: %+v %v", claims, err)
	}
	var recordedID string
	for _, task := range claims {
		switch task.Device {
		case "missing":
			task.Operation = "nonexistent"
			if !db.Jobs().PutTask("tenant", job.ID, task) {
				t.Fatal("record missing id")
			}
		case "recorded":
			op := operations.New("tenant", task.Device, "read", []byte(`{"paths":["/3/0/0"]}`), nil, time.Now())
			if err := db.Operations().Create(ctx, "tenant", op); err != nil {
				t.Fatal(err)
			}
			recordedID, task.Operation = op.ID, op.ID
			if !db.Jobs().PutTask("tenant", job.ID, task) {
				t.Fatal("record operation id")
			}
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Jobs().WithClock(func() time.Time { return time.Now().Add(24 * time.Hour) }).RecoverJobClaims(ctx); err != nil {
		t.Fatal(err)
	}
	srv := server.New(server.Config{})
	defer srv.Close()
	executor := operations.NewExecutor(srv, db.Operations(), operations.ExecutorOptions{})
	defer executor.Close()
	runner := apiv1.JobRunner{}
	apiv1.New(apiv1.Options{Jobs: db.Jobs(), Operations: db.Operations(), Executor: executor, ServerTenant: "tenant", JobRunner: &runner})
	if err := runner.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	ops, _, err := db.Operations().List(ctx, "tenant", operations.ListFilter{}, "", 100)
	if err != nil {
		t.Fatal(err)
	}
	counts := map[string]int{}
	for _, op := range ops {
		counts[op.Device]++
	}
	if len(ops) != 3 || counts["orphan"] != 1 || counts["missing"] != 1 || counts["recorded"] != 1 {
		t.Fatalf("duplicate or missing operations: counts=%v ops=%+v", counts, ops)
	}
	for _, task := range db.Jobs().ListTasks("tenant", job.ID, "") {
		if task.Status != "running" || task.Operation == "" || (task.Device == "recorded" && task.Operation != recordedID) {
			t.Fatalf("unexpected task: %+v", task)
		}
	}
	for _, op := range ops {
		if err := db.Operations().Update(ctx, "tenant", op.ID, operations.Queued, operations.Change{Status: operations.Sent, At: time.Now()}); err != nil {
			t.Fatal(err)
		}
		if err := db.Operations().Update(ctx, "tenant", op.ID, operations.Sent, operations.Change{Status: operations.Succeeded, At: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	if err := runner.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	got, ok := db.Jobs().Get("tenant", job.ID)
	if !ok || got.Status != "succeeded" {
		t.Fatalf("job did not complete: %+v", got)
	}
	if err := runner.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	ops, _, err = db.Operations().List(ctx, "tenant", operations.ListFilter{}, "", 100)
	if err != nil || len(ops) != 3 {
		t.Fatalf("operations after completion: %d %v", len(ops), err)
	}
}
