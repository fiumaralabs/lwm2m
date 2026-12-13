package admission

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestCancelledGapDuringCloseBarrierSurvivesRestart(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "admission.db")
	s, err := OpenSQLiteBindingStore(path)
	if err != nil {
		t.Fatal(err)
	}
	run, err := s.OpenRun(ctx)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC()
	done, err := s.BeginReceiptEffect()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AdvanceReceiptRun(ctx, at); err != nil {
		t.Fatal(err)
	}
	if err := run.CloseRunIfNoPending(ctx); err == nil {
		t.Fatal("clean close succeeded with an effect in flight")
	}
	s.mu.Lock()
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := s.MarkPendingReceiptGap(cancelled, "default", at, at, "effect_failed"); err == nil {
		t.Fatal("expected cancellation")
	}
	s.mu.Unlock()
	done()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = OpenSQLiteBindingStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.OpenRun(ctx); err != nil {
		t.Fatal(err)
	}
	gaps, err := s.ReceiptGaps(ctx, "default", at, at)
	if err != nil || len(gaps) == 0 {
		t.Fatalf("pending gap lost after close/reopen: gaps=%v err=%v", gaps, err)
	}
}
