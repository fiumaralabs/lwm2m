package admission

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestPruneUplinkReceiptsRollback(t *testing.T) {
	ctx := context.Background()
	s, err := OpenSQLiteBindingStore(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.GrandfatherIdentities(ctx, "a", []string{"id"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RecordCompletedUplink(ctx, "a", "id", "", "send", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := s.SetUplinkRetentionFloor(ctx, "a", 0); err != nil {
		t.Fatal(err)
	}
	// Fail only after SQLite has updated the floor from 0 to 1.
	if _, err := s.db.Exec(`CREATE TRIGGER fail_floor AFTER UPDATE ON admission_uplink_floors WHEN OLD.floor=0 AND NEW.floor=1 BEGIN SELECT RAISE(FAIL, 'injected after floor advance'); END`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.PruneUplinkReceipts(ctx, "a", 2); err == nil || !strings.Contains(err.Error(), "injected after floor advance") {
		t.Fatalf("expected failure after floor advance, got %v", err)
	}
	rows, err := s.ListUplinkReceipts(ctx, "a", 0, 10)
	if err != nil || len(rows) != 1 {
		t.Errorf("rollback rows: %+v %v", rows, err)
	}
	floor, err := s.UplinkRetentionFloor(ctx, "a")
	if err != nil || floor != 0 {
		t.Fatalf("rollback floor: %d %v", floor, err)
	}
}

func TestPruneUplinkReceiptsReopenSequence(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "db")
	s, err := OpenSQLiteBindingStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.GrandfatherIdentities(ctx, "a", []string{"id"}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if _, err := s.RecordCompletedUplink(ctx, "a", "id", "", "send", time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := s.ListUplinkReceipts(ctx, "a", 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	last := rows[len(rows)-1].ID
	if _, _, err := s.PruneUplinkReceipts(ctx, "a", last+1); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = OpenSQLiteBindingStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.RecordCompletedUplink(ctx, "a", "id", "", "send", time.Now()); err != nil {
		t.Fatal(err)
	}
	rows, err = s.ListUplinkReceipts(ctx, "a", 0, 10)
	if err != nil || len(rows) != 1 || rows[0].ID <= last {
		t.Fatalf("reopened: %+v %v", rows, err)
	}
}

func TestPruneUplinkReceiptsConcurrentPaging(t *testing.T) {
	ctx := context.Background()
	s, err := OpenSQLiteBindingStore(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.GrandfatherIdentities(ctx, "a", []string{"id"}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 50; i++ {
		if _, err := s.RecordCompletedUplink(ctx, "a", "id", "", "send", time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	var wg sync.WaitGroup
	wg.Add(2)
	errs := make(chan error, 2)
	go func() {
		defer wg.Done()
		for i := int64(1); i <= 50; i++ {
			if _, _, err := s.PruneUplinkReceipts(ctx, "a", i); err != nil {
				errs <- err
				return
			}
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 50; i++ {
			if _, err := s.ListUplinkReceipts(ctx, "a", 0, 10); err != nil {
				errs <- err
				return
			}
		}
	}()
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}

func TestPruneUplinkReceiptsTenantAndFloor(t *testing.T) {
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
	for _, tenant := range []string{"a", "b", "a", "a"} {
		if _, err := s.RecordCompletedUplink(ctx, tenant, "id", "", "send", time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := s.ListUplinkReceipts(ctx, "a", 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	bound := rows[1].ID
	deleted, floor, err := s.PruneUplinkReceipts(ctx, "a", bound)
	if err != nil || deleted != 1 || floor != bound-1 {
		t.Fatalf("prune: %d %d %v", deleted, floor, err)
	}
	rows, err = s.ListUplinkReceipts(ctx, "a", 0, 10)
	if err != nil || len(rows) != 2 || rows[0].ID != bound {
		t.Fatalf("a: %+v %v", rows, err)
	}
	other, err := s.ListUplinkReceipts(ctx, "b", 0, 10)
	if err != nil || len(other) != 1 {
		t.Fatalf("b: %+v %v", other, err)
	}
	otherFloor, err := s.UplinkRetentionFloor(ctx, "b")
	if err != nil || otherFloor != 0 {
		t.Fatalf("other floor: %d %v", otherFloor, err)
	}
	deleted, floor, err = s.PruneUplinkReceipts(ctx, "a", 1)
	if err != nil || deleted != 0 || floor != bound-1 {
		t.Fatalf("monotonic: %d %d %v", deleted, floor, err)
	}
}
