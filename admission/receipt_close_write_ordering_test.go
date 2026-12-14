package admission

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

// A write that times out waiting for the store lock publishes without that lock.
// A concurrent clean close must see the publication before closing the run.
func TestReceiptWriteFailurePublicationRacesCleanCloseRestart(t *testing.T) {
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
	if err := s.AdvanceReceiptRun(ctx, at); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	_, err = s.RecordCompletedUplink(cancelled, "default", "identity", "exchange", "notify", at)
	if !errors.Is(err, context.Canceled) || !s.HasPendingReceiptGaps() {
		s.mu.Unlock()
		t.Fatalf("write = %v, pending = %v", err, s.HasPendingReceiptGaps())
	}
	closed := make(chan error, 1)
	go func() { closed <- run.CloseRunIfNoPending(ctx) }()
	s.mu.Unlock()
	if err := <-closed; !errors.Is(err, ErrReceiptRunBusy) {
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

// If clean close wins, the receipt writer cannot begin and must not publish
// a new failure into the closed run.
func TestReceiptWriteRejectedAfterCleanCloseRestart(t *testing.T) {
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
	if err := run.CloseRunIfNoPending(ctx); err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC()
	if _, err := s.RecordCompletedUplink(ctx, "default", "identity", "exchange", "notify", at); err == nil {
		t.Fatal("write succeeded after close")
	}
	if s.HasPendingReceiptGaps() {
		t.Fatal("write published a gap after close")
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
	if err != nil || len(gaps) != 0 {
		t.Fatalf("unexpected gap after clean restart: %v, %v", gaps, err)
	}
}
