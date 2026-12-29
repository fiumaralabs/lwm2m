package postgres_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/fiumaralabs/lwm2m/apiv1"
	"github.com/fiumaralabs/lwm2m/store"
	"github.com/fiumaralabs/lwm2m/store/postgres"
)

func snapshotJob(id string) apiv1.Job {
	return apiv1.Job{ID: id, Target: apiv1.JobTarget{Selector: "env=prod"}, Action: apiv1.JobAction{Operation: []byte(`{}`)}, Rollout: apiv1.JobRollout{MaxConcurrent: 1}, TTLSeconds: 1}
}

func TestStartJobSnapshot(t *testing.T) {
	db, err := postgres.OpenDB(testDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	devices, jobs := db.Devices(), db.Jobs()
	for _, x := range []struct{ tenant, endpoint, env string }{{"a", "one", "prod"}, {"a", "two", "dev"}, {"b", "other", "prod"}} {
		if _, err := devices.Create(x.tenant, store.Device{Endpoint: x.endpoint, Labels: map[string]string{"env": x.env}}); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC()
	job := apiv1.Job{ID: "due", Target: apiv1.JobTarget{Selector: "env=prod"}, Action: apiv1.JobAction{Operation: []byte(`{}`)}, Rollout: apiv1.JobRollout{MaxConcurrent: 1}, TTLSeconds: 1}
	if err := jobs.Create("a", job); err != nil {
		t.Fatal(err)
	}
	started, err := jobs.StartJobSnapshot(context.Background(), devices, "a", "due", now)
	if err != nil || !started {
		t.Fatalf("start = %v, %v", started, err)
	}
	got, ok := jobs.Get("a", "due")
	if !ok || got.Status != "running" || got.StartedAt == nil || !got.StartedAt.Equal(now) {
		t.Fatalf("job = %+v, %v", got, ok)
	}
	tasks := jobs.ListTasks("a", "due", "")
	if len(tasks) != 1 || tasks[0].Device != "one" || tasks[0].Status != "pending" {
		t.Fatalf("tasks = %+v", tasks)
	}
}

func TestStartJobSnapshotEligibilityAndStore(t *testing.T) {
	dsn := testDSN(t)
	db, err := postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	other, err := postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	jobs := db.Jobs()
	now := time.Now().UTC()
	future := now.Add(time.Hour)
	job := snapshotJob("future")
	job.Rollout.StartAt = &future
	if err := jobs.Create("a", job); err != nil {
		t.Fatal(err)
	}
	if err := jobs.Create("a", snapshotJob("cancelled")); err != nil {
		t.Fatal(err)
	}
	if !jobs.UpdateStatus("a", "cancelled", "cancelled") {
		t.Fatal("cancel failed")
	}
	for _, id := range []string{"future", "cancelled", "missing"} {
		started, err := jobs.StartJobSnapshot(context.Background(), db.Devices(), "a", id, now)
		if err != nil || started {
			t.Fatalf("%s: %v %v", id, started, err)
		}
		if tasks := jobs.ListTasks("a", id, ""); len(tasks) != 0 {
			t.Fatalf("%s: tasks %+v", id, tasks)
		}
	}
	if started, err := jobs.StartJobSnapshot(context.Background(), other.Devices(), "a", "future", now); err == nil || started {
		t.Fatalf("mismatched stores: %v %v", started, err)
	}
}

func TestStartJobSnapshotConcurrentStarters(t *testing.T) {
	db, err := postgres.OpenDB(testDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Devices().Create("a", store.Device{Endpoint: "one", Labels: map[string]string{"env": "prod"}}); err != nil {
		t.Fatal(err)
	}
	if err := db.Jobs().Create("a", snapshotJob("job")); err != nil {
		t.Fatal(err)
	}
	type result struct {
		started bool
		err     error
	}
	results := make(chan result, 2)
	start := make(chan struct{})
	for i := 0; i < 2; i++ {
		go func() {
			<-start
			ok, err := db.Jobs().StartJobSnapshot(context.Background(), db.Devices(), "a", "job", time.Now().UTC())
			results <- result{ok, err}
		}()
	}
	close(start)
	count := 0
	for i := 0; i < 2; i++ {
		r := <-results
		if r.err != nil {
			t.Fatal(r.err)
		}
		if r.started {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("started %d times", count)
	}
	if tasks := db.Jobs().ListTasks("a", "job", ""); len(tasks) != 1 || tasks[0].Device != "one" {
		t.Fatalf("tasks: %+v", tasks)
	}
}

func TestStartJobSnapshotConcurrentDeviceTransaction(t *testing.T) {
	dsn := testDSN(t)
	db, err := postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Jobs().Create("a", snapshotJob("job")); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(ctx, `INSERT INTO devices(tenant,endpoint,payload) VALUES('a','one','{"endpoint":"one","labels":{"env":"prod"}}')`); err != nil {
		t.Fatal(err)
	}
	type result struct {
		started bool
		err     error
	}
	results := make(chan result, 1)
	go func() {
		ok, err := db.Jobs().StartJobSnapshot(ctx, db.Devices(), "a", "job", time.Now().UTC())
		results <- result{ok, err}
	}()
	r := <-results
	if r.err != nil || !r.started {
		t.Fatalf("start: %v %v", r.started, r.err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO devices(tenant,endpoint,payload) VALUES('a','two','{"endpoint":"two","labels":{"env":"prod"}}')`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	tasks := db.Jobs().ListTasks("a", "job", "")
	if len(tasks) != 0 {
		t.Fatalf("snapshot included uncommitted devices: %+v", tasks)
	}
}
