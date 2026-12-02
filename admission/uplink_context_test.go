package admission

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestUplinkReceiptSQLiteLockHonorsContext(t *testing.T) {
	path := filepath.Join(t.TempDir(), "admission.db")
	s, err := OpenSQLiteBindingStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.GrandfatherIdentities(context.Background(), "tenant", []string{"id"}); err != nil {
		t.Fatal(err)
	}
	other, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if _, err = other.Exec("BEGIN EXCLUSIVE"); err != nil {
		t.Fatal(err)
	}
	defer other.Exec("ROLLBACK")
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := s.RecordUplink(ctx, "tenant", "id", "exchange", "send", time.Now()); done <- err }()
	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("receipt error = %v, want context deadline exceeded", err)
		}
	case <-time.After(750 * time.Millisecond):
		t.Error("SQLite lock outlived context")
	}
}

func TestUplinkReceiptMutexHonorsContext(t *testing.T) {
	s, err := OpenSQLiteBindingStore(filepath.Join(t.TempDir(), "admission.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.mu.Lock()
	done := make(chan error, 1)
	ctx, cancel := context.WithCancel(context.Background())
	go func() { _, err := s.RecordUplink(ctx, "tenant", "id", "exchange", "send", time.Now()); done <- err }()
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("got %v, want context cancellation", err)
		}
	case <-time.After(750 * time.Millisecond):
		t.Error("receipt waited for mutex after context cancellation")
	}
	s.mu.Unlock()
}
