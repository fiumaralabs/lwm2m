package admission

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestReceiptUpgradeInsertFailureLeavesOriginal(t *testing.T) {
	ctx := context.Background()
	s, err := OpenSQLiteBindingStore(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.GrandfatherIdentities(ctx, "a", []string{"id"}); err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC()
	if _, err := s.RecordUplink(ctx, "a", "id", "peer:42", "send", at); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`CREATE TRIGGER reject_upgrade BEFORE INSERT ON admission_uplink_receipts WHEN NEW.kind='effect_completed' BEGIN SELECT RAISE(ABORT,'injected'); END`); err != nil {
		t.Fatal(err)
	}
	if fresh, err := s.RecordCompletedUplink(ctx, "a", "id", "peer:42", "send", at.Add(time.Second)); err == nil || fresh {
		t.Fatalf("upgrade: fresh=%v err=%v", fresh, err)
	}
	rows, err := s.ListUplinkReceipts(ctx, "a", 0, 10)
	if err != nil || len(rows) != 1 || rows[0].Kind != "existing_admission" {
		t.Fatalf("after failed upgrade: %+v %v", rows, err)
	}
	if found, err := s.HasUplink(ctx, "a", "id", "peer:42", at.Add(time.Second)); err != nil || found {
		t.Fatalf("dedup after failure: found=%v err=%v", found, err)
	}
	if _, err := s.db.Exec(`DROP TRIGGER reject_upgrade`); err != nil {
		t.Fatal(err)
	}
	if fresh, err := s.RecordCompletedUplink(ctx, "a", "id", "peer:42", "send", at.Add(2*time.Second)); err != nil || !fresh {
		t.Fatalf("retry: fresh=%v err=%v", fresh, err)
	}
	rows, err = s.ListUplinkReceipts(ctx, "a", rows[0].ID, 10)
	if err != nil || len(rows) != 1 || rows[0].Kind != "effect_completed" {
		t.Fatalf("after retry: %+v %v", rows, err)
	}
}
