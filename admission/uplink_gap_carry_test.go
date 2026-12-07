package admission

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestUplinkFailureCarriesGapAtomically(t *testing.T) {
	ctx := context.Background()
	s, err := OpenSQLiteBindingStore(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, tenant := range []string{"a", "b"} {
		if err := s.GrandfatherIdentities(ctx, tenant, []string{"id"}); err != nil {
			t.Fatal(err)
		}
	}
	at := time.Unix(1700000000, 0)
	if _, err := s.db.Exec(`CREATE TRIGGER fail_receipt BEFORE INSERT ON admission_uplink_receipts BEGIN SELECT RAISE(FAIL,'receipt failed'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RecordCompletedUplink(ctx, "a", "id", "", "send", at); err == nil {
		t.Fatal("expected receipt failure")
	}
	if _, err := s.db.Exec(`DROP TRIGGER fail_receipt`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`CREATE TRIGGER fail_gap BEFORE INSERT ON admission_receipt_gaps BEGIN SELECT RAISE(FAIL,'gap failed'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RecordCompletedUplink(ctx, "b", "id", "", "send", at.Add(time.Second)); err == nil {
		t.Fatal("expected gap insert failure")
	}
	rows, err := s.ListUplinkReceipts(ctx, "b", 0, 10)
	if err != nil || len(rows) != 0 {
		t.Fatalf("receipt committed on gap failure: %v %v", rows, err)
	}
	if _, err := s.db.Exec(`DROP TRIGGER fail_gap`); err != nil {
		t.Fatal(err)
	}
	if fresh, err := s.RecordCompletedUplink(ctx, "b", "id", "", "send", at.Add(2*time.Second)); err != nil || !fresh {
		t.Fatalf("retry: %v %v", fresh, err)
	}
	for _, tenant := range []string{"a", "b"} {
		gaps, err := s.ReceiptGaps(ctx, tenant, at, at.Add(2*time.Second))
		if err != nil {
			t.Fatal(err)
		}
		if len(gaps) != 1 {
			t.Fatalf("tenant %s gaps=%+v", tenant, gaps)
		}
		expected := at
		if tenant == "b" {
			expected = at.Add(time.Second)
		}
		if gaps[0].From.After(expected) || gaps[0].To.Before(expected) {
			t.Fatalf("gap does not cover failure: %+v", gaps[0])
		}
	}
	rows, err = s.ListUplinkReceipts(ctx, "b", 0, 10)
	if err != nil || len(rows) != 1 {
		t.Fatalf("retry receipts: %v %v", rows, err)
	}
}
