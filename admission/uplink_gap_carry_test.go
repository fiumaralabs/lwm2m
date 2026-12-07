package admission

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestCanceledUplinkReturnsWhileGapCommitIsBusy(t *testing.T) {
	s, err := OpenSQLiteBindingStore(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	at := time.Unix(1700000000, 0)
	s.gapMu.Lock()
	done := make(chan error, 1)
	go func() {
		_, err := s.RecordCompletedUplink(ctx, "a", "id", "", "send", at)
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("got %v", err)
		}
	case <-time.After(150 * time.Millisecond):
		t.Error("canceled write blocked on gap commit")
		s.gapMu.Unlock()
		<-done
		return
	}
	s.gapMu.Unlock()
	if err := s.GrandfatherIdentities(context.Background(), "a", []string{"id"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RecordCompletedUplink(context.Background(), "a", "id", "", "send", at.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	gaps, err := s.ReceiptGaps(context.Background(), "a", at, at.Add(time.Second))
	if err != nil || len(gaps) != 1 || gaps[0].From.After(at) || gaps[0].To.Before(at) {
		t.Fatalf("missing canceled write gap: %+v, %v", gaps, err)
	}
}

func TestUplinkCommitGateRespectsDeadlineAndCarriesFailures(t *testing.T) {
	s, err := OpenSQLiteBindingStore(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	if err := s.GrandfatherIdentities(ctx, "a", []string{"id"}); err != nil {
		t.Fatal(err)
	}
	at := time.Unix(1700000100, 0)
	s.gapMu.Lock()
	deadline, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := s.RecordCompletedUplink(deadline, "a", "id", "", "send", at); done <- err }()
	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("got %v", err)
		}
	case <-time.After(time.Second):
		t.Error("write did not honor its deadline")
		s.gapMu.Unlock()
		<-done
		return
	}
	s.gapMu.Unlock()
	if _, err := s.RecordCompletedUplink(ctx, "a", "id", "", "send", at.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	gaps, err := s.ReceiptGaps(ctx, "a", at, at.Add(time.Second))
	if err != nil || len(gaps) != 1 || gaps[0].From.After(at) || gaps[0].To.Before(at) {
		t.Fatalf("missing deadline gap: %+v, %v", gaps, err)
	}
}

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
