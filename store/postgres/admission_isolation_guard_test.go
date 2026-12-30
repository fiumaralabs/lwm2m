package postgres_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/admission"
	"github.com/fiumaralabs/lwm2m/internal/receipttesthook"
)

// commitWhileBlocked applies hold in another transaction, waits until run
// queues behind it, then commits it and returns run's error.
func commitWhileBlocked(t *testing.T, raw *sql.DB, hold string, run func() error) error {
	t.Helper()
	tx, err := raw.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	mustExec(t, tx, hold)
	done := make(chan error, 1)
	go func() { done <- run() }()
	waitBlockedBy(t, tx)
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return <-done
}

// A repeat that waits for the first use must recognise it once it commits.
func TestAdmissionBindIgnoresRepeatableReadDefault(t *testing.T) {
	repeatableReadDefault(t)
	f := openAdmission(t)
	b := admission.Binding{ExchangeID: "x", TenantID: "t", IdentityID: "i", Fingerprint: "f", RequestDigest: "r", DecisionDigest: "d"}
	var already bool
	err := commitWhileBlocked(t, f.raw, `INSERT INTO admission_exchange_bindings (exchange_id,tenant_id,identity_id,fingerprint,request_digest,decision_digest,applied) VALUES ('x','t','i','f','r','d',1)`, func() (err error) {
		already, err = f.store.BindAndMarkApplied(context.Background(), b)
		return err
	})
	if err != nil || !already {
		t.Fatalf("repeat of a concurrent first use: already=%t err=%v", already, err)
	}
}

// Prune must continue when another process updates a binding it is pruning.
func TestAdmissionPruneIgnoresRepeatableReadDefault(t *testing.T) {
	repeatableReadDefault(t)
	f := openAdmission(t)
	now := time.Now().UTC()
	expired := now.Add(-admission.DefaultBindingRetention - time.Hour).Format(time.RFC3339Nano)
	mustExec(t, f.raw, `INSERT INTO admission_exchange_bindings (exchange_id,tenant_id,identity_id,fingerprint,request_digest,decision_digest,applied,expires_at) VALUES ('x','t','i','f','r','d',1,$1)`, expired)
	err := commitWhileBlocked(t, f.raw, `UPDATE admission_exchange_bindings SET applied=applied`, func() error {
		return f.store.Prune(context.Background(), now)
	})
	if err != nil {
		t.Fatal(err)
	}
	var identity string
	if err := f.raw.QueryRow(`SELECT identity_id FROM admission_exchange_bindings WHERE exchange_id='x'`).Scan(&identity); err != nil || identity != "" {
		t.Fatalf("binding was not pruned: identity=%q err=%v", identity, err)
	}
}

// With one snapshot for the whole transaction, the prune would raise the floor
// past the in-flight receipt without deleting it.
func TestAdmissionUplinkPruneIgnoresRepeatableReadDefault(t *testing.T) {
	repeatableReadDefault(t)
	TestAdmissionUplinkPruneWaitsForInFlightReceipt(t)
}

// A gap published while a receipt commits is flushed in its own transaction,
// which must survive another process advancing the run.
func TestAdmissionGapFlushIgnoresRepeatableReadDefault(t *testing.T) {
	repeatableReadDefault(t)
	first, _, raw := openUplinkPair(t)
	ctx, at := context.Background(), time.Now().UTC()
	if _, err := first.OpenRun(ctx); err != nil {
		t.Fatal(err)
	}
	committed, resume := make(chan struct{}), make(chan struct{})
	receipttesthook.AfterReceiptCommit = func() { close(committed); <-resume }
	defer func() { receipttesthook.AfterReceiptCommit = nil }()
	recorded := make(chan error, 1)
	go func() {
		_, err := first.RecordUplink(ctx, "a", "id", "", "send", at)
		recorded <- err
	}()
	select {
	case <-committed:
	case err := <-recorded:
		t.Fatalf("receipt did not commit: %v", err)
	}
	// The canceled context publishes the gap in memory only.
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	markErr := first.MarkPendingReceiptGap(canceled, "b", at, at, "test")
	err := commitWhileBlocked(t, raw, `UPDATE admission_receipt_runs SET high_water_ns=high_water_ns+1`, func() error {
		close(resume)
		return <-recorded
	})
	if !errors.Is(markErr, context.Canceled) {
		t.Fatalf("mark gap: %v", markErr)
	}
	if err != nil || first.HasPendingReceiptGaps() {
		t.Fatalf("flush gap: pending=%t err=%v", first.HasPendingReceiptGaps(), err)
	}
	var gaps int
	if err := raw.QueryRow(`SELECT count(*) FROM admission_receipt_gaps WHERE tenant_id='b'`).Scan(&gaps); err != nil || gaps != 1 {
		t.Fatalf("durable gaps: %d %v", gaps, err)
	}
}
