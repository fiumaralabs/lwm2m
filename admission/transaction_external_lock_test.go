package admission

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

func TestCommitRestoredConcurrentExternalWriter(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "admission.db")
	s, err := OpenSQLiteBindingStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	other, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	conn, err := other.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	defer conn.ExecContext(ctx, "ROLLBACK")
	if _, err := conn.ExecContext(ctx, "INSERT INTO admission_stable_identities (tenant_id, identity_id) VALUES ('external','id')"); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- s.CommitRestored(ctx, func(tx *sql.Tx) error {
			var n int
			if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM admission_stable_identities").Scan(&n); err != nil {
				return err
			}
			_, err := tx.ExecContext(ctx, "INSERT INTO admission_stable_identities (tenant_id, identity_id) VALUES ('restored','id')")
			return err
		})
	}()
	select {
	case err := <-done:
		t.Fatalf("restored transaction returned while external lock held: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("restored transaction after external commit: %v", err)
		}
	case <-time.After(6 * time.Second):
		t.Fatal("restored transaction did not finish")
	}
}
