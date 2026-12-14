package admission

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestPreRunReceiptFailureSurvivesUncleanRestart(t *testing.T) {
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
	at := time.Now().UTC().Add(-time.Hour)
	s.mu.Lock()
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	_, err = s.RecordCompletedUplink(cancelled, "default", "identity", "exchange", "notify", at)
	if err == nil {
		s.mu.Unlock()
		t.Fatal("pre-run write must fail")
	}
	pending := s.HasPendingReceiptGaps()
	s.mu.Unlock()
	if !pending {
		if err := run.CloseRunIfNoPending(ctx); err != nil {
			t.Fatalf("close rejected write: %v", err)
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		return
	}
	if err := run.CloseRunIfNoPending(ctx); !errors.Is(err, ErrReceiptRunBusy) {
		t.Fatalf("close = %v", err)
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
		t.Fatalf("lost gap after restart: %v, %v", gaps, err)
	}
}
