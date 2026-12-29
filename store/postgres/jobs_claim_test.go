package postgres_test

import (
	"context"
	"github.com/fiumaralabs/lwm2m/operations"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/apiv1"
	"github.com/fiumaralabs/lwm2m/store/postgres"
	"github.com/fiumaralabs/lwm2m/store/storetest"
)

func TestClaimRecoveryAndFencing(t *testing.T) {
	db, err := postgres.OpenDB(testDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := time.Now()
	jobs := db.Jobs().WithClock(func() time.Time { return now })
	job := apiv1.Job{ID: "job", Target: apiv1.JobTarget{Devices: []string{"a"}}, Action: apiv1.JobAction{Operation: []byte(`{}`)}, Rollout: apiv1.JobRollout{MaxConcurrent: 1}, TTLSeconds: 60}
	for _, tenant := range []string{"one", "two"} {
		if err := jobs.Create(tenant, job); err != nil {
			t.Fatal(err)
		}
		if ok, err := jobs.StartJob(tenant, job.ID, []string{"a"}, now); !ok || err != nil {
			t.Fatalf("start %v %v", ok, err)
		}
	}
	old, err := jobs.ClaimTasks("one", job.ID)
	if err != nil || len(old) != 1 {
		t.Fatalf("claim %v %v", old, err)
	}
	other, err := jobs.ClaimTasks("two", job.ID)
	if err != nil || len(other) != 1 {
		t.Fatalf("claim %v %v", other, err)
	}
	r, ok := any(jobs).(interface {
		RecoverJobClaimsCount(context.Context) (int, error)
	})
	if !ok {
		t.Fatal("recovery unsupported")
	}
	n, err := r.RecoverJobClaimsCount(context.Background())
	if err != nil || n != 0 {
		t.Fatalf("live recovery %d %v", n, err)
	}
	if err := jobs.RenewJobClaims(context.Background(), "one", job.ID, old); err != nil {
		t.Fatalf("renew live claim: %v", err)
	}
	now = now.Add(6 * time.Minute)
	if err := jobs.RenewJobClaims(context.Background(), "one", job.ID, old); err == nil {
		t.Fatal("renewed expired claim")
	}
	n, err = r.RecoverJobClaimsCount(context.Background())
	if err != nil || n != 2 {
		t.Fatalf("expired recovery %d %v", n, err)
	}
	fresh, err := jobs.ClaimTasks("one", job.ID)
	if err != nil || len(fresh) != 1 || fresh[0].ClaimToken == old[0].ClaimToken {
		t.Fatalf("reclaim %v %v", fresh, err)
	}
	if jobs.PutTask("one", job.ID, old[0]) {
		t.Fatal("stale task accepted")
	}
	op := operations.New("one", "a", "read", []byte(`{"paths":["/3/0/0"]}`), nil, time.Now())
	op.Job = &job.ID
	op.ClaimToken = old[0].ClaimToken
	if err := db.Operations().Create(context.Background(), "one", op); err == nil {
		t.Fatal("stale operation accepted")
	}
	op.ClaimToken = fresh[0].ClaimToken
	op.Tenant = "two"
	if err := db.Operations().Create(context.Background(), "two", op); err == nil {
		t.Fatal("cross-tenant claim accepted")
	}
	op.Tenant = "one"
	if err := db.Operations().Create(context.Background(), "one", op); err != nil {
		t.Fatalf("live claim rejected: %v", err)
	}
	now = now.Add(6 * time.Minute)
	n, err = r.RecoverJobClaimsCount(context.Background())
	if err != nil || n != 1 {
		t.Fatalf("recorded operation recovery %d %v", n, err)
	}
	tasks := jobs.ListTasks("one", job.ID, "")
	if len(tasks) != 1 || tasks[0].Status != "running" || tasks[0].Operation != op.ID {
		t.Fatalf("recovered operation: %+v", tasks)
	}
}

func TestJobClaimsContract(t *testing.T) {
	db, err := postgres.OpenDB(testDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	jobs, ok := any(db.Jobs()).(interface {
		apiv1.JobStore
		ClaimTasks(string, string) ([]apiv1.JobTask, error)
	})
	if !ok {
		t.Fatal("PostgreSQL jobs does not support durable claims")
	}
	storetest.JobClaims(t, jobs)
}
