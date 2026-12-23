package postgres_test

import (
	"testing"

	"github.com/fiumaralabs/lwm2m/apiv1"
	"github.com/fiumaralabs/lwm2m/store/postgres"
)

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
	if !ok || got.Status != "scheduled" || got.Target.Devices == nil || len(got.Target.Devices) != 0 {
		t.Fatalf("reopen: %+v %v", got, ok)
	}
	if _, ok := s.Get("b", "z"); ok {
		t.Fatal("tenant leak")
	}
	list := s.List("a")
	if len(list) != 2 || list[0].ID != "a" || list[1].ID != "z" {
		t.Fatalf("list: %+v", list)
	}
}
