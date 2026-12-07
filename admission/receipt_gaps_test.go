package admission

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestReceiptGapsPersistAndFilter(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "store.db")
	s, err := OpenSQLiteBindingStore(path)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, g := range []struct {
		tenant   string
		from, to time.Time
		reason   string
	}{
		{"a", start, start.Add(time.Minute), "write_failed"},
		{"a", start.Add(3 * time.Minute), start.Add(4 * time.Minute), "write_failed"},
		{"b", start, start.Add(time.Minute), "write_failed"},
		{"a", start, start.Add(time.Minute), "write_failed"},
	} {
		if err := s.RecordReceiptGap(ctx, g.tenant, g.from, g.to, g.reason); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = OpenSQLiteBindingStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	got, err := s.ReceiptGaps(ctx, "a", start.Add(30*time.Second), start.Add(2*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || !got[0].From.Equal(start) || !got[0].To.Equal(start.Add(time.Minute)) || got[0].Reason != "write_failed" {
		t.Fatalf("gaps = %#v", got)
	}
	got, err = s.ReceiptGaps(ctx, "b", start, start.Add(time.Minute))
	if err != nil || len(got) != 1 {
		t.Fatalf("tenant b: %#v, %v", got, err)
	}
}
