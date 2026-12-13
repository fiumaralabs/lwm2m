package admission

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestReceiptCommitCarriesConcurrentFailure(t *testing.T) {
	for _, seed := range []bool{false, true} {
		t.Run(fmt.Sprintf("seed=%v", seed), func(t *testing.T) { testReceiptCommitRace(t, seed, false) })
	}
}

func TestReceiptCommitLateGapFlushFailure(t *testing.T) {
	testReceiptCommitRace(t, true, true)
}

func testReceiptCommitRace(t *testing.T, seed, failFlush bool) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "db")
	s, err := OpenSQLiteBindingStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.db.Exec(`PRAGMA journal_mode=DELETE`); err != nil {
		t.Fatal(err)
	}
	if err := s.GrandfatherIdentities(ctx, "a", []string{"id"}); err != nil {
		t.Fatal(err)
	}
	if failFlush {
		if _, err := s.db.Exec(`CREATE TRIGGER reject_late BEFORE INSERT ON admission_receipt_gaps WHEN NEW.tenant_id='b' BEGIN SELECT RAISE(FAIL, 'injected flush failure'); END`); err != nil {
			t.Fatal(err)
		}
	}
	reader, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	// A fresh reader cannot acquire a shared lock once the writer has reached
	// the PENDING lock while committing in rollback-journal mode.
	probe, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer probe.Close()
	rtx, err := reader.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer rtx.Rollback()
	var count int
	if err := rtx.QueryRow(`SELECT count(*) FROM admission_uplink_receipts`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	at := time.Unix(1700000000, 0)
	if seed {
		s.addPendingGaps(map[string]ReceiptGap{"a": {From: at, To: at, Reason: "receipt_write_failed"}})
	}
	done := make(chan error, 1)
	go func() {
		_, err := s.RecordCompletedUplink(ctx, "a", "id", "", "send", at.Add(time.Second))
		done <- err
	}()
	deadline := time.After(2 * time.Second)
	for {
		var n int
		err := probe.QueryRow(`SELECT count(*) FROM admission_uplink_receipts`).Scan(&n)
		if err != nil {
			if !strings.Contains(err.Error(), "database is locked") {
				t.Fatalf("probe read: %v", err)
			}
			break
		}
		select {
		case err := <-done:
			t.Fatalf("writer returned before commit was blocked: %v", err)
		case <-deadline:
			t.Fatal("writer did not reach commit")
		case <-time.After(time.Millisecond):
		}
	}
	failedAt := at.Add(2 * time.Second)
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := s.RecordCompletedUplink(canceled, "b", "id", "", "send", failedAt); !errors.Is(err, context.Canceled) {
		t.Fatalf("failed write: %v", err)
	}
	if err := rtx.Rollback(); err != nil {
		t.Fatal(err)
	}
	err = <-done
	if failFlush {
		if err == nil || !strings.Contains(err.Error(), "injected flush failure") {
			t.Fatalf("expected flush error, got %v", err)
		}
		if s.pendingGaps.Load() == nil {
			t.Fatal("flush failure lost pending gaps")
		}
		if _, err := s.db.Exec(`DROP TRIGGER reject_late`); err != nil {
			t.Fatal(err)
		}
		if _, err := s.RecordCompletedUplink(ctx, "a", "id", "", "send", at.Add(3*time.Second)); err != nil {
			t.Fatal(err)
		}
	} else if err != nil {
		t.Fatalf("receipt commit: %v", err)
	}
	gaps, err := s.ReceiptGaps(ctx, "b", failedAt, failedAt)
	if err != nil || len(gaps) == 0 {
		t.Fatalf("receipt committed after failure without carrying failure gap: %+v, %v", gaps, err)
	}
	// Verify the late gap is durable, not merely visible in the in-memory snapshot.
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenSQLiteBindingStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	gaps, err = reopened.ReceiptGaps(ctx, "b", failedAt, failedAt)
	if err != nil || len(gaps) == 0 {
		t.Fatalf("late gap lost after reopening: %+v, %v", gaps, err)
	}
}
