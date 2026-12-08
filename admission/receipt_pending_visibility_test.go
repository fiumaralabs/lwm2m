package admission

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestPendingReceiptGapScopeAndFlush(t *testing.T) {
	s, err := OpenSQLiteBindingStore(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	at := time.Unix(1700000000, 0).UTC()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.RecordCompletedUplink(ctx, "a", "id", "", "send", at); err == nil {
		t.Fatal("expected cancellation")
	}
	for _, tc := range []struct {
		tenant   string
		from, to time.Time
		want     int
	}{{"a", at, at, 1}, {"b", at, at, 0}, {"a", at.Add(time.Nanosecond), at.Add(time.Second), 0}} {
		gaps, err := s.ReceiptGaps(context.Background(), tc.tenant, tc.from, tc.to)
		if err != nil || len(gaps) != tc.want {
			t.Fatalf("%+v: gaps=%+v err=%v", tc, gaps, err)
		}
	}
	if !s.HasPendingReceiptGaps() {
		t.Fatal("gap is not pending")
	}
	if err := s.GrandfatherIdentities(context.Background(), "a", []string{"id"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RecordCompletedUplink(context.Background(), "a", "id", "", "send", at.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	gaps, err := s.ReceiptGaps(context.Background(), "a", at, at)
	if err != nil || len(gaps) != 1 || s.HasPendingReceiptGaps() {
		t.Fatalf("after flush: %+v %v", gaps, err)
	}
}
