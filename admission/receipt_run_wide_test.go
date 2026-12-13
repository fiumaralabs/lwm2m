package admission

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestAbandonedRunCoversFailedWritesAndFutureTenants(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "run.db")
	s, err := OpenSQLiteBindingStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.GrandfatherIdentities(ctx, "b", []string{"id"}); err != nil {
		t.Fatal(err)
	}
	run, err := s.OpenRun(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var started int64
	if err := s.db.QueryRow(`SELECT started_ns FROM admission_receipt_runs WHERE id=?`, run.id).Scan(&started); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`CREATE TRIGGER reject_receipt BEFORE INSERT ON admission_uplink_receipts BEGIN SELECT RAISE(FAIL,'injected'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RecordCompletedUplink(ctx, "b", "id", "", "send", time.Now()); err == nil {
		t.Fatal("expected failed write")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = OpenSQLiteBindingStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	next, err := s.OpenRun(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer next.CloseRun(ctx)
	if err := s.GrandfatherIdentities(ctx, "later", []string{"id"}); err != nil {
		t.Fatal(err)
	}
	for _, tenant := range []string{"b", "later"} {
		gaps, err := s.ReceiptGaps(ctx, tenant, time.Unix(0, started), time.Now().Add(time.Hour))
		if err != nil || len(gaps) != 1 || gaps[0].Reason != "unclean_shutdown" || gaps[0].From.UnixNano() != started-int64(ReceiptDedupWindow) {
			t.Fatalf("%s: gaps=%+v err=%v", tenant, gaps, err)
		}
		after, err := s.ReceiptGaps(ctx, tenant, gaps[0].To.Add(time.Nanosecond), gaps[0].To.Add(time.Hour))
		if err != nil || len(after) != 0 {
			t.Fatalf("%s: later gaps=%+v err=%v", tenant, after, err)
		}
	}
}

func TestCleanRunHasNoRunWideGap(t *testing.T) {
	ctx := context.Background()
	s, err := OpenSQLiteBindingStore(filepath.Join(t.TempDir(), "run.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	start := time.Now()
	run, err := s.OpenRun(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := run.CloseRun(ctx); err != nil {
		t.Fatal(err)
	}
	next, err := s.OpenRun(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer next.CloseRun(ctx)
	gaps, err := s.ReceiptGaps(ctx, "unseen", start, time.Now().Add(time.Hour))
	if err != nil || len(gaps) != 0 {
		t.Fatalf("clean run: gaps=%+v err=%v", gaps, err)
	}
}
