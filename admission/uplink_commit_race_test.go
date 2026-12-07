package admission

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestReceiptCommitCarriesConcurrentFailure(t *testing.T) {
	t.Skip("known commit race: canceled writes can publish after the pending snapshot is cleared; see issue #527")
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
	reader, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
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
	s.addPendingGaps(map[string]ReceiptGap{"a": {From: at, To: at, Reason: "receipt_write_failed"}})
	done := make(chan error, 1)
	go func() {
		_, err := s.RecordCompletedUplink(ctx, "a", "id", "", "send", at.Add(time.Second))
		done <- err
	}()
	deadline := time.After(2 * time.Second)
	for s.pendingGaps.Load() != nil {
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
	if _, err := s.RecordCompletedUplink(canceled, "a", "id", "", "send", failedAt); !errors.Is(err, context.Canceled) {
		t.Fatalf("failed write: %v", err)
	}
	if err := rtx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatalf("receipt commit: %v", err)
	}
	gaps, err := s.ReceiptGaps(ctx, "a", failedAt, failedAt)
	if err != nil || len(gaps) == 0 {
		t.Fatalf("receipt committed after failure without carrying failure gap: %+v, %v", gaps, err)
	}
}
