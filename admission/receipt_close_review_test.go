package admission

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestCancelledMarkRacesPublicCloseAndSurvivesRestart(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "runs.db")
	s, err := OpenSQLiteBindingStore(path)
	if err != nil {
		t.Fatal(err)
	}
	run, err := s.OpenRun(ctx)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC()
	s.mu.Lock()
	if s.HasPendingReceiptGaps() {
		t.Fatal("unexpected pending gap")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	err = s.MarkPendingReceiptGap(cancelled, "default", at, at, "effect_failed")
	if !errors.Is(err, context.Canceled) || !s.HasPendingReceiptGaps() {
		s.mu.Unlock()
		t.Fatalf("mark: %v, pending=%v", err, s.HasPendingReceiptGaps())
	}
	closed := make(chan error, 1)
	go func() { closed <- run.CloseRun(ctx) }()
	s.mu.Unlock()
	if err := <-closed; !errors.Is(err, ErrReceiptRunBusy) {
		t.Fatalf("close should refuse pending gap: %v", err)
	}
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
		t.Fatalf("gap lost: %v %v", gaps, err)
	}
}

func TestReceiptRunReopenAfterCleanClose(t *testing.T) {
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
	if err := old.CloseRunIfNoPending(ctx); err != nil {
		t.Fatal(err)
	}
	next, err := s.OpenRun(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := old.CloseRun(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.AdvanceReceiptRun(ctx, time.Now()); err != nil {
		t.Fatalf("new run rejected advance: %v", err)
	}
	if err := next.CloseRun(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestPublicCloseAndOpenRefuseInFlightReceipt(t *testing.T) {
	ctx := context.Background()
	s, err := OpenSQLiteBindingStore(filepath.Join(t.TempDir(), "runs.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	run, err := s.OpenRun(ctx)
	if err != nil {
		t.Fatal(err)
	}
	done, err := s.BeginReceiptEffect()
	if err != nil {
		t.Fatal(err)
	}
	if err := run.CloseRun(ctx); !errors.Is(err, ErrReceiptRunBusy) {
		t.Fatalf("close: %v", err)
	}
	if _, err := s.OpenRun(ctx); !errors.Is(err, ErrReceiptRunBusy) {
		t.Fatalf("open: %v", err)
	}
	done()
	if err := run.CloseRun(ctx); err != nil {
		t.Fatal(err)
	}
}
