package admission

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

func TestUplinkReceiptWriteLockHonorsContext(t *testing.T) {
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
	if _, err := other.Exec("BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	defer other.Exec("ROLLBACK")
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := s.RecordUplink(ctx, "tenant", "id", "exchange", "send", time.Now()); done <- err }()
	select {
	case err := <-done:
		if err == nil {
			t.Error("write lock accepted receipt")
		}
	case <-time.After(750 * time.Millisecond):
		t.Error("write lock outlived context")
	}
}
