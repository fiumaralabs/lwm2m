package admission

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

func TestBindingStoreOpenSpecialPaths(t *testing.T) {
	for _, path := range []string{"", ":memory:", "file:busy-timeout-test?mode=memory&cache=shared"} {
		t.Run(path, func(t *testing.T) {
			s, err := OpenSQLiteBindingStore(path)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			var timeout int
			if err := s.db.QueryRow("PRAGMA busy_timeout").Scan(&timeout); err != nil {
				t.Fatal(err)
			}
			if timeout != 5000 {
				t.Fatalf("busy_timeout = %d, want 5000", timeout)
			}
		})
	}
}

func TestBindingStoreBusyTimeoutOnEveryConnection(t *testing.T) {
	s, err := OpenSQLiteBindingStore(filepath.Join(t.TempDir(), "admission db.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	// Force distinct physical connections, then force replacement of both.
	s.db.SetMaxOpenConns(2)
	s.db.SetMaxIdleConns(0)
	for round := 0; round < 2; round++ {
		first, err := s.db.Conn(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		second, err := s.db.Conn(context.Background())
		if err != nil {
			first.Close()
			t.Fatal(err)
		}
		for i, conn := range []*sql.Conn{first, second} {
			var timeout int
			if err := conn.QueryRowContext(context.Background(), "PRAGMA busy_timeout").Scan(&timeout); err != nil {
				t.Fatal(err)
			}
			if timeout != 5000 {
				t.Errorf("round %d connection %d busy_timeout = %d, want 5000", round, i, timeout)
			}
		}
		first.Close()
		second.Close()
	}
}
