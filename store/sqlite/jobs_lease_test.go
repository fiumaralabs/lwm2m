package sqlite_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/apiv1"
	"github.com/fiumaralabs/lwm2m/operations"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
)

func TestRecoveryDoesNotResetLiveClaim(t *testing.T) {
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "jobs.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	job := apiv1.Job{ID: "job", Target: apiv1.JobTarget{Devices: []string{"device"}}, Action: apiv1.JobAction{Operation: []byte(`{"type":"read","paths":["/3/0/0"]}`)}, Rollout: apiv1.JobRollout{MaxConcurrent: 1}, TTLSeconds: 60}
	if err := db.Jobs().Create("tenant", job); err != nil {
		t.Fatal(err)
	}
	if ok, err := db.Jobs().StartJob("tenant", job.ID, job.Target.Devices, time.Now()); !ok || err != nil {
		t.Fatalf("start: %v %v", ok, err)
	}
	claimed, err := db.Jobs().ClaimTasks("tenant", job.ID)
	if err != nil || len(claimed) != 1 {
		t.Fatalf("claim: %v %v", claimed, err)
	}
	if err := db.Jobs().RecoverJobClaims(context.Background()); err != nil {
		t.Fatal(err)
	}
	tasks := db.Jobs().ListTasks("tenant", job.ID, "")
	if len(tasks) != 1 || tasks[0].Status != "dispatching" {
		t.Fatalf("recovery reset a live claim: %+v", tasks)
	}
}

// stalledClaimer pauses runner A just after its durable claim commits.
type stalledClaimer struct {
	*sqlite.Jobs
	claims  chan []apiv1.JobTask
	release chan struct{}
}

func (s *stalledClaimer) ClaimTasks(tenant, job string) ([]apiv1.JobTask, error) {
	tasks, err := s.Jobs.ClaimTasks(tenant, job)
	s.claims <- tasks
	<-s.release
	return tasks, err
}

func TestExpiredClaimReclaimedOnlyAfterExpiry(t *testing.T) {
	path := filepath.Join(t.TempDir(), "jobs.db")
	a, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	b, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	now := time.Now()
	ja := a.Jobs().WithClock(func() time.Time { return now })
	jb := b.Jobs().WithClock(func() time.Time { return now })
	job := apiv1.Job{ID: "job", Target: apiv1.JobTarget{Devices: []string{"device"}}, Rollout: apiv1.JobRollout{MaxConcurrent: 1}, Action: apiv1.JobAction{Operation: []byte(`{"type":"read","paths":["/3/0/0"]}`)}, TTLSeconds: 60}
	if err := ja.Create("tenant", job); err != nil {
		t.Fatal(err)
	}
	if ok, err := ja.StartJob("tenant", job.ID, job.Target.Devices, now); !ok || err != nil {
		t.Fatalf("start: %v %v", ok, err)
	}
	srvA := server.New(server.Config{})
	defer srvA.Close()
	executorA := operations.NewExecutor(srvA, a.Operations(), operations.ExecutorOptions{})
	defer executorA.Close()
	stalled := &stalledClaimer{Jobs: ja, claims: make(chan []apiv1.JobTask, 1), release: make(chan struct{})}
	runnerA := apiv1.JobRunner{}
	apiv1.New(apiv1.Options{Jobs: stalled, Operations: a.Operations(), Executor: executorA, ServerTenant: "tenant", JobRunner: &runnerA})
	ctxA, stopA := context.WithCancel(context.Background())
	doneA := make(chan error, 1)
	go func() { doneA <- runnerA.Tick(ctxA) }()
	old := <-stalled.claims
	if len(old) != 1 {
		stopA()
		close(stalled.release)
		<-doneA
		t.Fatalf("claim A: %v", old)
	}
	stopA()
	close(stalled.release)
	if err := <-doneA; err == nil {
		t.Fatal("stopped runner returned no error")
	}
	if err := jb.RecoverJobClaims(context.Background()); err != nil {
		t.Fatal(err)
	}
	blocked, err := jb.ClaimTasks("tenant", job.ID)
	if err != nil || len(blocked) != 0 {
		t.Fatalf("premature reclaim: %v %v", blocked, err)
	}
	now = now.Add(24 * time.Hour)
	if err := jb.RecoverJobClaims(context.Background()); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	srv := server.New(server.Config{})
	defer srv.Close()
	executor := operations.NewExecutor(srv, b.Operations(), operations.ExecutorOptions{})
	defer executor.Close()
	runner := apiv1.JobRunner{}
	apiv1.New(apiv1.Options{Jobs: jb, Operations: b.Operations(), Executor: executor, ServerTenant: "tenant", JobRunner: &runner})
	if err := runner.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	old[0].Status = "running"
	if ja.PutTask("tenant", job.ID, old[0]) {
		t.Fatal("stale claimant overwrote live claim")
	}
	ops, _, err := b.Operations().List(ctx, "tenant", operations.ListFilter{}, "", 100)
	if err != nil || len(ops) != 1 {
		t.Fatalf("operations: %d %v", len(ops), err)
	}
	for _, change := range []struct{ from, to operations.Status }{{operations.Queued, operations.Sent}, {operations.Sent, operations.Succeeded}} {
		if err := b.Operations().Update(ctx, "tenant", ops[0].ID, change.from, operations.Change{Status: change.to, At: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	if err := runner.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	got, ok := jb.Get("tenant", job.ID)
	if !ok || got.Status != "succeeded" {
		t.Fatalf("job: %+v", got)
	}
	if err := runner.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	ops, _, err = b.Operations().List(ctx, "tenant", operations.ListFilter{}, "", 100)
	if err != nil || len(ops) != 1 {
		t.Fatalf("operations after completion: %d %v", len(ops), err)
	}
}

func TestClaimRenewalProtectsLiveLease(t *testing.T) {
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "jobs.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := time.Now()
	jobs := db.Jobs().WithClock(func() time.Time { return now })
	job := apiv1.Job{ID: "renew", Target: apiv1.JobTarget{Devices: []string{"device"}}, Action: apiv1.JobAction{Operation: []byte(`{"type":"read","paths":["/3/0/0"]}`)}, Rollout: apiv1.JobRollout{MaxConcurrent: 1}, TTLSeconds: 60}
	if err := jobs.Create("tenant", job); err != nil {
		t.Fatal(err)
	}
	if ok, err := jobs.StartJob("tenant", job.ID, job.Target.Devices, now); !ok || err != nil {
		t.Fatalf("start: %v %v", ok, err)
	}
	claims, err := jobs.ClaimTasks("tenant", job.ID)
	if err != nil || len(claims) != 1 {
		t.Fatalf("claim: %v %v", claims, err)
	}
	renewer, ok := any(jobs).(interface {
		RenewJobClaims(context.Context, string, string, []apiv1.JobTask) error
	})
	if !ok {
		t.Fatal("store cannot renew claims")
	}
	now = now.Add(4 * time.Minute)
	if err := renewer.RenewJobClaims(context.Background(), "tenant", job.ID, claims); err != nil {
		t.Fatal(err)
	}
	now = now.Add(2 * time.Minute)
	if err := jobs.RecoverJobClaims(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := jobs.ListTasks("tenant", job.ID, ""); len(got) != 1 || got[0].Status != "dispatching" {
		t.Fatalf("renewed claim reset: %+v", got)
	}
	now = now.Add(4 * time.Minute)
	if err := jobs.RecoverJobClaims(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := jobs.ListTasks("tenant", job.ID, ""); len(got) != 1 || got[0].Status != "pending" {
		t.Fatalf("expired claim not recovered: %+v", got)
	}
}

// blockedRecordingJobs holds runner A after operation creation while renewals continue.
type blockedRecordingJobs struct {
	*sqlite.Jobs
	renewals chan int64
	clock    func() time.Time
	entered  chan struct{}
	release  chan struct{}
}

func (s *blockedRecordingJobs) RenewJobClaims(ctx context.Context, tenant, job string, tasks []apiv1.JobTask) error {
	at := s.clock().UnixNano()
	err := s.Jobs.RenewJobClaims(ctx, tenant, job, tasks)
	if err == nil {
		select {
		case s.renewals <- at:
		default:
		}
	}
	return err
}
func (s *blockedRecordingJobs) PutTask(tenant, job string, task apiv1.JobTask) bool {
	if task.Status == "running" && task.ClaimToken != "" {
		close(s.entered)
		<-s.release
	}
	return s.Jobs.PutTask(tenant, job, task)
}
func TestLiveRunnerRenewalSurvivesConcurrentRecovery(t *testing.T) {
	path := filepath.Join(t.TempDir(), "jobs.db")
	a, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	b, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	var clock atomic.Int64
	clock.Store(time.Now().UnixNano())
	now := func() time.Time { return time.Unix(0, clock.Load()) }
	ja, jb := a.Jobs().WithClock(now), b.Jobs().WithClock(now)
	job := apiv1.Job{ID: "job", Target: apiv1.JobTarget{Devices: []string{"device"}}, Rollout: apiv1.JobRollout{MaxConcurrent: 1}, Action: apiv1.JobAction{Operation: []byte(`{"type":"read","paths":["/3/0/0"]}`)}, TTLSeconds: 60}
	if err := ja.Create("tenant", job); err != nil {
		t.Fatal(err)
	}
	if ok, err := ja.StartJob("tenant", job.ID, job.Target.Devices, now()); !ok || err != nil {
		t.Fatalf("start: %v %v", ok, err)
	}
	held := &blockedRecordingJobs{Jobs: ja, renewals: make(chan int64, 1), clock: now, entered: make(chan struct{}), release: make(chan struct{})}
	srv := server.New(server.Config{})
	defer srv.Close()
	ex := operations.NewExecutor(srv, a.Operations(), operations.ExecutorOptions{})
	defer ex.Close()
	runnerA := apiv1.JobRunner{ClaimRenewalInterval: time.Millisecond}
	apiv1.New(apiv1.Options{Jobs: held, Operations: a.Operations(), Executor: ex, ServerTenant: "tenant", JobRunner: &runnerA})
	done := make(chan error, 1)
	go func() { done <- runnerA.Tick(context.Background()) }()
	select {
	case <-held.entered:
	case <-time.After(5 * time.Second):
		close(held.release)
		<-done
		t.Fatal("runner did not dispatch")
	}
	target := clock.Add(int64(4 * time.Minute))
	deadline := time.After(5 * time.Second)
	for {
		select {
		case at := <-held.renewals:
			if at >= target {
				goto renewed
			}
		case <-deadline:
			close(held.release)
			<-done
			t.Fatal("runner did not renew after clock advance")
		}
	}
renewed:
	clock.Add(int64(2 * time.Minute))
	if err := jb.RecoverJobClaims(context.Background()); err != nil {
		close(held.release)
		<-done
		t.Fatal(err)
	}
	tasks := jb.ListTasks("tenant", job.ID, "")
	if len(tasks) != 1 || tasks[0].Status != "dispatching" {
		close(held.release)
		<-done
		t.Fatalf("recovery reset live claim: %+v", tasks)
	}
	exB := operations.NewExecutor(srv, b.Operations(), operations.ExecutorOptions{})
	defer exB.Close()
	runnerB := apiv1.JobRunner{}
	apiv1.New(apiv1.Options{Jobs: jb, Operations: b.Operations(), Executor: exB, ServerTenant: "tenant", JobRunner: &runnerB})
	if err := runnerB.Tick(context.Background()); err != nil {
		close(held.release)
		<-done
		t.Fatal(err)
	}
	close(held.release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	ops, _, err := b.Operations().List(context.Background(), "tenant", operations.ListFilter{}, "", 100)
	if err != nil || len(ops) != 1 {
		t.Fatalf("operations: %d %v", len(ops), err)
	}
}

func TestExpiredRunnerCannotSubmitAfterCancellation(t *testing.T) {
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "jobs.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := time.Now()
	jobs := db.Jobs().WithClock(func() time.Time { return now })
	job := apiv1.Job{ID: "job", Target: apiv1.JobTarget{Devices: []string{"device"}}, Rollout: apiv1.JobRollout{MaxConcurrent: 1}, Action: apiv1.JobAction{Operation: []byte(`{"type":"read","paths":["/3/0/0"]}`)}, TTLSeconds: 60}
	if err := jobs.Create("tenant", job); err != nil {
		t.Fatal(err)
	}
	if ok, err := jobs.StartJob("tenant", job.ID, job.Target.Devices, now); !ok || err != nil {
		t.Fatalf("start: %v %v", ok, err)
	}
	srv := server.New(server.Config{})
	defer srv.Close()
	executor := operations.NewExecutor(srv, db.Operations(), operations.ExecutorOptions{})
	defer executor.Close()
	stalled := &stalledClaimer{Jobs: jobs, claims: make(chan []apiv1.JobTask, 1), release: make(chan struct{})}
	runner := apiv1.JobRunner{}
	apiv1.New(apiv1.Options{Jobs: stalled, Operations: db.Operations(), Executor: executor, ServerTenant: "tenant", JobRunner: &runner})
	done := make(chan error, 1)
	go func() { done <- runner.Tick(context.Background()) }()
	<-stalled.claims
	now = now.Add(6 * time.Minute)
	if err := jobs.RecoverJobClaims(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !jobs.UpdateStatus("tenant", job.ID, "cancelled") {
		t.Fatal("cancel failed")
	}
	close(stalled.release)
	<-done
	ops, _, err := db.Operations().List(context.Background(), "tenant", operations.ListFilter{}, "", 100)
	if err != nil || len(ops) != 0 {
		t.Fatalf("cancelled job created %d operations: %v", len(ops), err)
	}
}

// A claimant can lose ownership after its final renewal but before Create.
func TestOperationInsertFencesCancelledJob(t *testing.T) {
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "jobs.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := time.Now()
	jobs := db.Jobs().WithClock(func() time.Time { return now })
	job := apiv1.Job{ID: "job", Target: apiv1.JobTarget{Devices: []string{"device"}}, Rollout: apiv1.JobRollout{MaxConcurrent: 1}, Action: apiv1.JobAction{Operation: []byte(`{"type":"read","paths":["/3/0/0"]}`)}, TTLSeconds: 60}
	if err := jobs.Create("tenant", job); err != nil {
		t.Fatal(err)
	}
	if ok, err := jobs.StartJob("tenant", job.ID, job.Target.Devices, now); !ok || err != nil {
		t.Fatalf("start: %v %v", ok, err)
	}
	claim, err := jobs.ClaimTasks("tenant", job.ID)
	if err != nil || len(claim) != 1 {
		t.Fatalf("claim: %v %v", claim, err)
	}
	op := operations.New("tenant", "device", "read", []byte(`{"paths":["/3/0/0"]}`), nil, now)
	op.Job = &job.ID
	op.ClaimToken = claim[0].ClaimToken
	now = now.Add(6 * time.Minute)
	if err := jobs.RecoverJobClaims(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !jobs.UpdateStatus("tenant", job.ID, "cancelled") {
		t.Fatal("cancel failed")
	}
	if err := db.Operations().Create(context.Background(), "tenant", op); err == nil {
		t.Fatal("stale operation was inserted")
	}
	got, _, err := db.Operations().List(context.Background(), "tenant", operations.ListFilter{}, "", 10)
	if err != nil || len(got) != 0 {
		t.Fatalf("operations: %v %v", got, err)
	}
}

func TestRenewalIgnoresAlreadyRecordedTask(t *testing.T) {
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "jobs.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	jobs := db.Jobs()
	now := time.Now()
	job := apiv1.Job{ID: "job", Target: apiv1.JobTarget{Devices: []string{"device"}}, Rollout: apiv1.JobRollout{MaxConcurrent: 1}, Action: apiv1.JobAction{Operation: []byte(`{"type":"read","paths":["/3/0/0"]}`)}, TTLSeconds: 60}
	if err := jobs.Create("tenant", job); err != nil {
		t.Fatal(err)
	}
	if ok, err := jobs.StartJob("tenant", job.ID, job.Target.Devices, now); !ok || err != nil {
		t.Fatalf("start: %v %v", ok, err)
	}
	tasks, err := jobs.ClaimTasks("tenant", job.ID)
	if err != nil || len(tasks) != 1 {
		t.Fatalf("claim: %v %v", tasks, err)
	}
	recorded := tasks[0]
	recorded.Status = "running"
	recorded.Operation = "op"
	if !jobs.PutTask("tenant", job.ID, recorded) {
		t.Fatal("record failed")
	}
	if err := jobs.RenewJobClaims(context.Background(), "tenant", job.ID, tasks); err != nil {
		t.Fatalf("already recorded task: %v", err)
	}
}

func TestOperationInsertFencesCancellationWithLiveLease(t *testing.T) {
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "jobs.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	jobs := db.Jobs()
	now := time.Now()
	job := apiv1.Job{ID: "job", Target: apiv1.JobTarget{Devices: []string{"device"}}, Rollout: apiv1.JobRollout{MaxConcurrent: 1}, Action: apiv1.JobAction{Operation: []byte(`{"type":"read","paths":["/3/0/0"]}`)}, TTLSeconds: 60}
	if err := jobs.Create("tenant", job); err != nil {
		t.Fatal(err)
	}
	if ok, err := jobs.StartJob("tenant", job.ID, job.Target.Devices, now); !ok || err != nil {
		t.Fatalf("start: %v %v", ok, err)
	}
	tasks, err := jobs.ClaimTasks("tenant", job.ID)
	if err != nil || len(tasks) != 1 {
		t.Fatalf("claim: %v %v", tasks, err)
	}
	if !jobs.UpdateStatus("tenant", job.ID, "cancelled") {
		t.Fatal("cancel failed")
	}
	op := operations.New("tenant", "device", "read", []byte(`{"paths":["/3/0/0"]}`), nil, now)
	op.Job = &job.ID
	op.ClaimToken = tasks[0].ClaimToken
	if err := db.Operations().Create(context.Background(), "tenant", op); err == nil {
		t.Fatal("cancelled job operation was inserted")
	}
}

func TestRenewalChecksExpiryAfterWaitingForWriter(t *testing.T) {
	path := filepath.Join(t.TempDir(), "jobs.db")
	db, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var clock atomic.Int64
	clock.Store(time.Now().UnixNano())
	now := func() time.Time { return time.Unix(0, clock.Load()) }
	jobs := db.Jobs().WithClock(now)
	job := apiv1.Job{ID: "job", Target: apiv1.JobTarget{Devices: []string{"device"}}, Rollout: apiv1.JobRollout{MaxConcurrent: 1}, Action: apiv1.JobAction{Operation: []byte(`{"type":"read","paths":["/3/0/0"]}`)}, TTLSeconds: 60}
	if err := jobs.Create("tenant", job); err != nil {
		t.Fatal(err)
	}
	if ok, err := jobs.StartJob("tenant", job.ID, job.Target.Devices, now()); !ok || err != nil {
		t.Fatalf("start: %v %v", ok, err)
	}
	tasks, err := jobs.ClaimTasks("tenant", job.ID)
	if err != nil || len(tasks) != 1 {
		t.Fatalf("claim: %v %v", tasks, err)
	}
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	conn, err := raw.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err = conn.ExecContext(context.Background(), "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	called := make(chan struct{}, 1)
	jobs = jobs.WithClock(func() time.Time {
		select {
		case called <- struct{}{}:
		default:
		}
		return now()
	})
	done := make(chan error, 1)
	go func() { done <- jobs.RenewJobClaims(context.Background(), "tenant", job.ID, tasks) }()
	select {
	case <-called:
	case <-time.After(300 * time.Millisecond):
	}
	clock.Add(int64(6 * time.Minute))
	if _, err = conn.ExecContext(context.Background(), "COMMIT"); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err == nil {
		t.Fatal("renewed claim after expiry while waiting for writer")
	}
}
