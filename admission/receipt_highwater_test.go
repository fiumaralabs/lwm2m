package admission

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestReceiptRunHighWaterBoundaries(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "db")
	s, err := OpenSQLiteBindingStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	clean, err := s.OpenRun(ctx)
	if err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	if err := s.MarkPendingReceiptGap(ctx, "a", future, future, "effect_failed"); err != nil {
		t.Fatal(err)
	}
	if err := clean.CloseRun(ctx); err != nil {
		t.Fatal(err)
	}
	next, err := s.OpenRun(ctx)
	if err != nil {
		t.Fatal(err)
	}
	gaps, err := s.ReceiptGaps(ctx, "b", future, future)
	if err != nil || len(gaps) != 0 {
		t.Fatalf("clean run: gaps=%v err=%v", gaps, err)
	}
	if err := s.GrandfatherIdentities(ctx, "b", []string{"id"}); err != nil {
		t.Fatal(err)
	}
	later := future.Add(time.Hour)
	if _, err := s.RecordUplink(ctx, "b", "id", "", "send", later); err != nil {
		t.Fatal(err)
	}
	_ = next
	recovered, err := s.OpenRun(ctx)
	if err != nil {
		t.Fatal(err)
	}
	gaps, err = s.ReceiptGaps(ctx, "b", later, later)
	if err != nil || len(gaps) == 0 {
		t.Fatalf("missing accepted high-water: gaps=%v err=%v", gaps, err)
	}
	after := later.Add(time.Nanosecond)
	gaps, err = s.ReceiptGaps(ctx, "b", after, after)
	if err != nil || len(gaps) != 0 {
		t.Fatalf("past recovered run: gaps=%v err=%v", gaps, err)
	}
	if err := recovered.CloseRun(ctx); err != nil {
		t.Fatal(err)
	}
}
