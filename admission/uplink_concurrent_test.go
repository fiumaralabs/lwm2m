package admission

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

func TestUplinkReceiptsConcurrentExternalWriter(t *testing.T) {
	path := filepath.Join(t.TempDir(), "admission.db")
	s, err := OpenSQLiteBindingStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	if err := s.GrandfatherIdentities(ctx, "tenant", []string{"id"}); err != nil {
		t.Fatal(err)
	}
	dsn := url.URL{Scheme: "file", Path: path, RawQuery: "_pragma=busy_timeout%285000%29"}
	other, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	other.SetMaxOpenConns(1)
	if _, err := other.Exec(`CREATE TABLE competing_writes (n INTEGER)`); err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	errs := make(chan error, 2)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-start
		for i := 0; i < 200; i++ {
			// Busy handlers are not fair. Give the simulated external process a
			// bounded retry when the store repeatedly reacquires the write lock.
			for attempt := 0; ; attempt++ {
				_, err := other.Exec(`INSERT INTO competing_writes VALUES (?)`, i)
				if err == nil {
					break
				}
				var sqliteErr *sqlite.Error
				if attempt >= 10 || !errors.As(err, &sqliteErr) || sqliteErr.Code()&0xff != sqlite3.SQLITE_BUSY {
					errs <- fmt.Errorf("external writer i=%d: %w", i, err)
					return
				}
				time.Sleep(10 * time.Millisecond)
			}
		}
	}()
	go func() {
		defer wg.Done()
		<-start
		for i := 0; i < 200; i++ {
			fresh, err := s.RecordCompletedUplink(ctx, "tenant", "id", fmt.Sprint(i), "notify", time.Now())
			if err != nil {
				errs <- fmt.Errorf("store RecordCompletedUplink i=%d: %w", i, err)
				return
			}
			if !fresh {
				errs <- fmt.Errorf("store RecordCompletedUplink i=%d: receipt not fresh", i)
				return
			}
		}
	}()
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	var count int
	if err := s.db.QueryRow(`SELECT count(*) FROM admission_uplink_receipts WHERE kind='effect_completed'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 200 {
		t.Errorf("completed receipts = %d, want 200", count)
	}
}
