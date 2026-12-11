package admission

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestPendingGapHighWaterFailureRetainsGap(t *testing.T) {
	for _, tc := range []struct {
		name            string
		openRun, cancel bool
	}{
		{"canceled write", true, true},
		{"no open run", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := OpenSQLiteBindingStore(filepath.Join(t.TempDir(), "db"))
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			ctx := context.Background()
			if tc.openRun {
				if _, err := s.OpenRun(ctx); err != nil {
					t.Fatal(err)
				}
			}
			if tc.cancel {
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			}
			at := time.Now().UTC()
			if err := s.MarkPendingReceiptGap(ctx, "default", at, at, "effect_failed"); err == nil {
				t.Fatal("expected high-water error")
			}
			gaps, err := s.ReceiptGaps(context.Background(), "default", at, at)
			if err != nil || len(gaps) != 1 || gaps[0].Reason != "effect_failed" || !s.HasPendingReceiptGaps() {
				t.Fatalf("pending gap lost: gaps=%v err=%v", gaps, err)
			}
		})
	}
}
