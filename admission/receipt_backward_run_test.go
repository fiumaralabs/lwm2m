package admission

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestAdvanceReceiptRunMinimumTimestampSurvivesUncleanRestart(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "db")
	s, err := OpenSQLiteBindingStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.OpenRun(ctx); err != nil {
		t.Fatal(err)
	}
	at := time.Unix(0, -1<<63).UTC()
	if err := s.AdvanceReceiptRun(ctx, at); err != nil {
		t.Fatal(err)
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
	gaps, err := s.ReceiptGaps(ctx, "tenant", at, at)
	if err != nil || len(gaps) == 0 {
		t.Fatalf("missing minimum timestamp gap: gaps=%v err=%v", gaps, err)
	}
}

func TestAdvanceReceiptRunBeforeStartSurvivesUncleanRestart(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "db")
	s, err := OpenSQLiteBindingStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.OpenRun(ctx); err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(-time.Hour)
	if err := s.AdvanceReceiptRun(ctx, at); err != nil {
		t.Fatal(err)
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
	gaps, err := s.ReceiptGaps(ctx, "tenant", at, at)
	if err != nil || len(gaps) == 0 {
		t.Fatalf("missing gap at earlier accepted time: gaps=%v err=%v", gaps, err)
	}
}
