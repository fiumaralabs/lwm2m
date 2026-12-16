package admission

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

func TestUplinkReceiptsConcurrentExternalWriterHeldLock(t *testing.T) {
	for _, snapshot := range []bool{false, true} {
		name := "write-lock"
		if snapshot {
			name = "read-snapshot-then-write-lock"
		}
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			path := filepath.Join(t.TempDir(), "admission.db")
			s, err := OpenSQLiteBindingStore(path)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			if err := s.GrandfatherIdentities(ctx, "tenant", []string{"id"}); err != nil {
				t.Fatal(err)
			}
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
			if snapshot {
				if _, err := conn.ExecContext(ctx, "BEGIN"); err != nil {
					t.Fatal(err)
				}
				var n int
				if err := conn.QueryRowContext(ctx, "SELECT count(*) FROM admission_uplink_receipts").Scan(&n); err != nil {
					t.Fatal(err)
				}
			} else if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
				t.Fatal(err)
			}
			defer conn.ExecContext(ctx, "ROLLBACK")
			if _, err := conn.ExecContext(ctx, "INSERT INTO admission_stable_identities (tenant_id, identity_id) VALUES ('other','other')"); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() {
				fresh, err := s.RecordCompletedUplink(ctx, "tenant", "id", "exchange", "notify", time.Now())
				if err == nil && !fresh {
					err = sql.ErrNoRows
				}
				done <- err
			}()
			select {
			case err := <-done:
				t.Fatalf("receipt returned while external lock held: %v", err)
			case <-time.After(300 * time.Millisecond):
			}
			if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-done:
				if err != nil {
					t.Fatalf("receipt after external commit: %v", err)
				}
			case <-time.After(6 * time.Second):
				t.Fatal("receipt did not complete after external commit")
			}
		})
	}
}
