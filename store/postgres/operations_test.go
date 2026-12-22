package postgres_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/operations"
	"github.com/fiumaralabs/lwm2m/store"
	"github.com/fiumaralabs/lwm2m/store/postgres"
	"github.com/fiumaralabs/lwm2m/store/storetest"
)

func TestOperationsContract(t *testing.T) {
	storetest.Operations(t, func(t *testing.T) store.Operations {
		db, err := postgres.OpenDB(testDSN(t))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		return db.Operations()
	})
}

func TestOperationsReopenAndRequestID(t *testing.T) {
	dsn := testDSN(t)
	db, err := postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	step, job := 2, "job"
	op := operations.New("tenant", "device", "read", nil, nil, time.Now().UTC())
	op.Job, op.JobStep, op.RequestID = &job, &step, "request-1"
	if err := db.Operations().Create(ctx, "tenant", op); err != nil {
		t.Fatal(err)
	}
	if err := db.Operations().Update(ctx, "tenant", op.ID, operations.Queued, operations.Change{Status: operations.Sent, At: op.CreatedAt}); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	got, err := db.Operations().Unfinished(ctx)
	if err != nil || len(got) != 1 || got[0].Tenant != "tenant" || got[0].ID != op.ID || got[0].Status != operations.Sent || got[0].JobStep == nil || *got[0].JobStep != step {
		t.Fatalf("unfinished after reopen: %+v, %v", got, err)
	}
	items, _, err := db.Operations().List(ctx, "tenant", operations.ListFilter{RequestID: "request-1"}, "", 10)
	if err != nil || len(items) != 1 || items[0].ID != op.ID {
		t.Fatalf("request ID match: %+v, %v", items, err)
	}
	items, _, err = db.Operations().List(ctx, "tenant", operations.ListFilter{RequestID: "other"}, "", 10)
	if err != nil || len(items) != 0 {
		t.Fatalf("request ID mismatch: %+v, %v", items, err)
	}
	op.ID, op.ClaimToken = "claimed", "missing-lease"
	if err := db.Operations().Create(ctx, "tenant", op); err == nil {
		t.Fatal("unvalidated job claim accepted")
	}
	if _, err := db.Operations().Get(ctx, "tenant", op.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("rejected claim stored: %v", err)
	}
}
