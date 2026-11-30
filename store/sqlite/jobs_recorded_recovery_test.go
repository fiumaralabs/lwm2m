package sqlite_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/apiv1"
	"github.com/fiumaralabs/lwm2m/operations"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
)

func TestRecoverRecordedOperationWithoutJobMetadata(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "jobs.db")
	db, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	job := apiv1.Job{ID: "job", Target: apiv1.JobTarget{Devices: []string{"dev"}}, Action: apiv1.JobAction{Operation: []byte(`{"type":"read"}`)}, Rollout: apiv1.JobRollout{MaxConcurrent: 1}, TTLSeconds: 60}
	if err := db.Jobs().Create("tenant", job); err != nil {
		t.Fatal(err)
	}
	if ok, err := db.Jobs().StartJob("tenant", job.ID, []string{"dev"}, time.Now()); !ok || err != nil {
		t.Fatalf("start: %v %v", ok, err)
	}
	tasks, err := db.Jobs().ClaimTasks("tenant", job.ID)
	if err != nil || len(tasks) != 1 {
		t.Fatalf("claim: %v %v", tasks, err)
	}
	op := operations.New("tenant", "dev", "read", []byte(`{"paths":["/3/0/0"]}`), nil, time.Now())
	if err := db.Operations().Create(ctx, "tenant", op); err != nil {
		t.Fatal(err)
	}
	tasks[0].Operation = op.ID
	if !db.Jobs().PutTask("tenant", job.ID, tasks[0]) {
		t.Fatal("record operation")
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
	tasks = db.Jobs().ListTasks("tenant", job.ID, "")
	if len(tasks) != 1 || tasks[0].Status != "running" || tasks[0].Operation != op.ID {
		t.Fatalf("recorded operation must not be redispatched: %+v", tasks)
	}
}
