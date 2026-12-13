package admission

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestCancelledReceiptWriteLeavesRunUnclean(t *testing.T) {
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
	s.mu.Lock()
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	_, err = s.RecordUplink(cancelled, "default", "identity", "exchange", "send", at)
	if err == nil || !s.HasPendingReceiptGaps() {
		s.mu.Unlock()
		t.Fatalf("expected cancellation and pending gap: %v", err)
	}
	s.mu.Unlock()
	if err := run.CloseRunIfNoPending(ctx); err != ErrReceiptRunBusy {
		t.Fatalf("expected busy run: %v", err)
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
		t.Fatalf("receipt failure lost after restart: gaps=%v err=%v", gaps, err)
	}
}
