package admission

import (
	"context"
	"database/sql"
	"net/url"
	"path/filepath"
	"testing"
	"time"
)

func openExternalWriter(path string) (*sql.DB, error) {
	dsn := url.URL{Scheme: "file", Path: path, RawQuery: "_pragma=busy_timeout%285000%29"}
	return sql.Open("sqlite", dsn.String())
}

func TestExternalWriterCommitWaitsForReader(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "admission.db")
	s, err := OpenSQLiteBindingStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	other, err := openExternalWriter(path)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	writer, err := other.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	if _, err := writer.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	defer writer.ExecContext(ctx, "ROLLBACK")
	if _, err := writer.ExecContext(ctx, "INSERT INTO admission_stable_identities (tenant_id, identity_id) VALUES ('other','other')"); err != nil {
		t.Fatal(err)
	}
	reader, err := s.db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if _, err := reader.ExecContext(ctx, "BEGIN"); err != nil {
		t.Fatal(err)
	}
	defer reader.ExecContext(ctx, "ROLLBACK")
	var count int
	if err := reader.QueryRowContext(ctx, "SELECT count(*) FROM admission_receipt_runs").Scan(&count); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := writer.ExecContext(ctx, "COMMIT"); done <- err }()
	select {
	case err := <-done:
		t.Fatalf("commit returned while reader held a snapshot: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	if _, err := reader.ExecContext(ctx, "COMMIT"); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("commit after reader released snapshot: %v", err)
		}
	case <-time.After(6 * time.Second):
		t.Fatal("commit did not complete after reader released snapshot")
	}
}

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
			other, err := openExternalWriter(path)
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
