package admission

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestReceiptRunCrashRecovery(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "run.db")
	s, err := OpenSQLiteBindingStore(path)
	if err != nil {
		t.Fatal(err)
	}
	run, err := s.OpenRun(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var startedNS int64
	if err := s.db.QueryRow(`SELECT started_ns FROM admission_receipt_runs WHERE id=?`, run.id).Scan(&startedNS); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	for _, tenant := range []string{"a", "b"} {
		if err := s.GrandfatherIdentities(ctx, tenant, []string{"id"}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.RecordUplink(ctx, tenant, "id", "exchange", "send", start); err != nil {
			t.Fatal(err)
		}
	}
	_ = run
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
	for _, tenant := range []string{"a", "b"} {
		gaps, err := s.ReceiptGaps(ctx, tenant, start.Add(-time.Hour), time.Now().Add(time.Hour))
		if err != nil || len(gaps) != 1 || gaps[0].Reason != "unclean_shutdown" || gaps[0].From.UnixNano() != startedNS-int64(ReceiptDedupWindow) || gaps[0].To.Before(start) {
			t.Fatalf("%s: gaps=%+v err=%v", tenant, gaps, err)
		}
	}
	if err := s.GrandfatherIdentities(ctx, "clean", []string{"id"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RecordUplink(ctx, "clean", "id", "clean", "send", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := next.CloseRun(ctx); err != nil {
		t.Fatal(err)
	}
	third, err := s.OpenRun(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := third.CloseRun(ctx); err != nil {
		t.Fatal(err)
	}
	cleanGaps, err := s.ReceiptGaps(ctx, "clean", start.Add(-time.Hour), time.Now().Add(time.Hour))
	if err != nil || len(cleanGaps) != 1 || cleanGaps[0].Reason != "unclean_shutdown" || cleanGaps[0].From.UnixNano() != startedNS-int64(ReceiptDedupWindow) {
		t.Fatalf("historical run-wide gap=%+v err=%v", cleanGaps, err)
	}
	gaps, err := s.ReceiptGaps(ctx, "a", start.Add(-time.Hour), time.Now().Add(time.Hour))
	if err != nil || len(gaps) != 1 {
		t.Fatalf("duplicate gaps=%+v err=%v", gaps, err)
	}
}
