package admission

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestReceiptGapValidationAndBoundaries(t *testing.T) {
	s, err := OpenSQLiteBindingStore(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	from := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	to := from.Add(time.Second)
	for _, tc := range []struct {
		tenant   string
		from, to time.Time
		reason   string
	}{
		{"", from, to, "failed"}, {"a", to, from, "failed"}, {"a", from, to, ""},
		{"a", time.Date(2500, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2500, 1, 2, 0, 0, 0, 0, time.UTC), "failed"},
	} {
		if err := s.RecordReceiptGap(ctx, tc.tenant, tc.from, tc.to, tc.reason); err == nil {
			t.Errorf("accepted invalid gap: %#v", tc)
		}
	}
	if err := s.RecordReceiptGap(ctx, "a", from, to, "failed"); err != nil {
		t.Fatal(err)
	}
	for _, at := range []time.Time{from, to} {
		gaps, err := s.ReceiptGaps(ctx, "a", at, at)
		if err != nil || len(gaps) != 1 {
			t.Fatalf("boundary %v: %#v %v", at, gaps, err)
		}
	}
	if _, err := s.ReceiptGaps(ctx, "", from, to); err == nil {
		t.Fatal("empty tenant accepted")
	}
	if _, err := s.ReceiptGaps(ctx, "a", to, from); err == nil {
		t.Fatal("reversed range accepted")
	}
	if _, err := s.ReceiptGaps(ctx, "a", time.Date(2500, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2500, 1, 2, 0, 0, 0, 0, time.UTC)); err == nil {
		t.Fatal("out-of-range query accepted")
	}
}
