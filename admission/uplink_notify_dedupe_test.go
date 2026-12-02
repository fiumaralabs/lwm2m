package admission

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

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
