package admission

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestReceiptRunCloseAfterPendingGapPublication(t *testing.T) {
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
	if s.HasPendingReceiptGaps() {
		t.Fatal("unexpected pending gap")
	}
	if err := s.MarkPendingReceiptGap(ctx, "default", at, at, "effect_failed"); err != nil {
		t.Fatal(err)
	}
	if err := run.CloseRunIfNoPending(ctx); err != ErrReceiptRunBusy {
		t.Fatalf("expected busy run, got %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = OpenSQLiteBindingStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err = s.OpenRun(ctx); err != nil {
		t.Fatal(err)
	}
	gaps, err := s.ReceiptGaps(ctx, "default", at, at)
	if err != nil || len(gaps) == 0 {
		t.Fatalf("gap lost after check/close interleaving: gaps=%v err=%v", gaps, err)
	}
}

func TestReceiptRunRejectsPublicationAfterCleanClose(t *testing.T) {
	for _, path := range []string{":memory:", filepath.Join(t.TempDir(), "admission.db")} {
		t.Run(path, func(t *testing.T) {
			ctx := context.Background()
			s, err := OpenSQLiteBindingStore(path)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			run, err := s.OpenRun(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if err := run.CloseRunIfNoPending(ctx); err != nil {
				t.Fatal(err)
			}
			at := time.Now().UTC()
			if err := s.MarkPendingReceiptGap(ctx, "default", at, at, "effect_failed"); err == nil {
				t.Fatal("publication after clean close succeeded")
			}
			if err := s.AdvanceReceiptRun(ctx, at); err == nil {
				t.Fatal("advance after clean close succeeded")
			}
		})
	}
}
