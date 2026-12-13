package admission

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestDelayedNotifyUpgradesLegacyReceiptWithAttemptTime(t *testing.T) {
	ctx := context.Background()
	s, err := OpenSQLiteBindingStore(filepath.Join(t.TempDir(), "receipts.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.GrandfatherIdentities(ctx, "tenant", []string{"identity"}); err != nil {
		t.Fatal(err)
	}
	first := time.Unix(1700000000, 0)
	attempt := first.Add(200 * time.Second)
	if _, err := s.RecordUplink(ctx, "tenant", "identity", "peer:42", "notify", first); err != nil {
		t.Fatal(err)
	}
	if fresh, err := s.RecordCompletedUplinkAtFirstAcceptance(ctx, "tenant", "identity", "peer:42", "notify", attempt, first); err != nil || !fresh {
		t.Fatalf("upgrade: fresh=%v err=%v", fresh, err)
	}
	var accepted int64
	if err := s.db.QueryRow(`SELECT accepted_at FROM admission_uplink_receipts WHERE kind='effect_completed'`).Scan(&accepted); err != nil {
		t.Fatal(err)
	}
	if accepted != attempt.UnixNano() {
		t.Errorf("accepted_at = %d, want attempt %d", accepted, attempt.UnixNano())
	}
	for _, tc := range []struct {
		offset time.Duration
		seen   bool
	}{{246 * time.Second, true}, {247 * time.Second, false}} {
		seen, err := s.HasUplink(ctx, "tenant", "identity", "peer:42", first.Add(tc.offset))
		if err != nil || seen != tc.seen {
			t.Errorf("at %v: seen=%v want=%v err=%v", tc.offset, seen, tc.seen, err)
		}
	}
}

func TestCompletedNotifyReceiptDeduplicatesLogicalKey(t *testing.T) {
	ctx := context.Background()
	s, err := OpenSQLiteBindingStore(filepath.Join(t.TempDir(), "receipts.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.GrandfatherIdentities(ctx, "tenant", []string{"identity"}); err != nil {
		t.Fatal(err)
	}
	at := time.Unix(1700000000, 0)
	for i := 0; i < 2; i++ {
		_, err := s.RecordCompletedUplink(ctx, "tenant", "identity", "peer:62000", "notify", at)
		if err != nil {
			t.Fatal(err)
		}
	}
	var count int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM admission_uplink_receipts WHERE tenant_id=? AND identity_id=? AND exchange_key=? AND kind='effect_completed'`, "tenant", "identity", "peer:62000").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("completed notify receipts = %d, want 1", count)
	}
}
