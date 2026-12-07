package admission

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestReceiptRunRecoveryRollbackAndStaleClose(t *testing.T) {
	ctx := context.Background()
	s, err := OpenSQLiteBindingStore(filepath.Join(t.TempDir(), "runs.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	old, err := s.OpenRun(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.GrandfatherIdentities(ctx, "a", []string{"id"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RecordUplink(ctx, "a", "id", "x", "send", time.Now()); err != nil {
		t.Fatal(err)
	}
	// Retention must not erase the set of tenants affected by a crash.
	if _, err := s.db.Exec(`DELETE FROM admission_uplink_receipts`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`CREATE TRIGGER reject_gap BEFORE INSERT ON admission_receipt_gaps BEGIN SELECT RAISE(ABORT,'injected'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.OpenRun(ctx); err == nil {
		t.Fatal("recovery committed despite failed gap")
	}
	if _, err := s.db.Exec(`DROP TRIGGER reject_gap`); err != nil {
		t.Fatal(err)
	}
	next, err := s.OpenRun(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := old.CloseRun(ctx); err != nil {
		t.Fatal(err)
	}
	// A stale close must not mark the new run clean.
	if _, err := s.RecordUplink(ctx, "a", "id", "y", "send", time.Now()); err != nil {
		t.Fatal(err)
	}
	_, err = s.OpenRun(ctx)
	if err != nil {
		t.Fatal(err)
	}
	gaps, err := s.ReceiptGaps(ctx, "a", time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
	if err != nil || len(gaps) != 2 {
		t.Fatalf("gaps=%+v err=%v", gaps, err)
	}
	if err := next.CloseRun(ctx); err != nil {
		t.Fatal(err)
	}
}
