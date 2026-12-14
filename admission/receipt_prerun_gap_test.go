package admission

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestPreRunReceiptFailureSurvivesUncleanRestart(t *testing.T) {
	for _, method := range []string{"acceptance", "completed", "first_acceptance"} {
		t.Run(method, func(t *testing.T) {
			ctx := context.Background()
			path := filepath.Join(t.TempDir(), "admission.db")
			s, err := OpenSQLiteBindingStore(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.GrandfatherIdentities(ctx, "default", []string{"identity"}); err != nil {
				t.Fatal(err)
			}
			run, err := s.OpenRun(ctx)
			if err != nil {
				t.Fatal(err)
			}
			var start int64
			if err := s.db.QueryRow(`SELECT started_ns FROM admission_receipt_runs WHERE id=?`, run.id).Scan(&start); err != nil {
				t.Fatal(err)
			}
			at := time.Unix(0, start).Add(-ReceiptDedupWindow - time.Second)
			var fresh bool
			switch method {
			case "acceptance":
				fresh, err = s.RecordUplink(ctx, "default", "identity", "exchange", "notify", at)
			case "completed":
				fresh, err = s.RecordCompletedUplink(ctx, "default", "identity", "exchange", "notify", at)
			case "first_acceptance":
				fresh, err = s.RecordCompletedUplinkAtFirstAcceptance(ctx, "default", "identity", "exchange", "notify", at, at)
			}
			if err == nil || fresh {
				t.Fatalf("pre-run write accepted: fresh=%v err=%v", fresh, err)
			}
			if s.HasPendingReceiptGaps() {
				t.Fatal("rejected pre-run write published a gap")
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
			var count int
			if err := s.db.QueryRow(`SELECT count(*) FROM admission_uplink_receipts`).Scan(&count); err != nil || count != 0 {
				t.Fatalf("rejected write survived restart: count=%d err=%v", count, err)
			}
		})
	}
}
