package postgres_test

import (
	"errors"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/apiv1"
	"github.com/fiumaralabs/lwm2m/store/postgres"
	"github.com/fiumaralabs/lwm2m/store/storetest"
)

func TestJobsContract(t *testing.T) {
	storetest.Jobs(t, func() apiv1.JobStore {
		db, err := postgres.OpenDB(testDSN(t))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		return db.Jobs()
	})
}

func TestJobsCreateListReopen(t *testing.T) {
	dsn := testDSN(t)
	db, err := postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	s := db.Jobs()
	if err := s.Create("a", apiv1.Job{ID: "invalid"}); err == nil {
		t.Fatal("invalid job accepted")
	}
	j := apiv1.Job{ID: "z", Target: apiv1.JobTarget{Devices: []string{}}, Action: apiv1.JobAction{Operation: []byte(`{}`)}, Rollout: apiv1.JobRollout{MaxConcurrent: 1}, TTLSeconds: 1}
	if err := s.Create("a", j); err != nil {
		t.Fatal(err)
	}
	if err := s.Create("a", j); err == nil {
		t.Fatal("duplicate accepted")
	}
	j.ID = "a"
	if err := s.Create("a", j); err != nil {
		t.Fatal(err)
	}
	if err := s.Create("b", j); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.StartJob("a", "z", []string{"device"}, time.Now().UTC()); err != nil || !ok {
		t.Fatalf("start: %v %v", ok, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s = db.Jobs()
	got, ok := s.Get("a", "z")
	if !ok || got.Status != "running" || got.Counts.Pending != 1 || got.Target.Devices == nil || len(got.Target.Devices) != 0 {
		t.Fatalf("reopen: %+v %v", got, ok)
	}
	if tasks := s.ListTasks("a", "z", ""); len(tasks) != 1 || tasks[0].Device != "device" || tasks[0].Status != "pending" {
		t.Fatalf("reopen tasks: %+v", tasks)
	}
	if _, _, err := s.ReplayJob("a", "key"); !errors.Is(err, errors.ErrUnsupported) {
		t.Fatalf("replay error: %v", err)
	}
	if _, err := s.CreateJobResult("a", "key", apiv1.JobCreateResult{}); !errors.Is(err, errors.ErrUnsupported) {
		t.Fatalf("create result error: %v", err)
	}
	if _, ok := s.Get("b", "z"); ok {
		t.Fatal("tenant leak")
	}
	list := s.List("a")
	if len(list) != 2 || list[0].ID != "a" || list[1].ID != "z" {
		t.Fatalf("list: %+v", list)
	}
}
