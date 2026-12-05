package admission

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"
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
	other, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	other.SetMaxOpenConns(1)
	if _, err := other.Exec(`PRAGMA busy_timeout=5000`); err != nil {
		t.Fatal(err)
	}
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
			if _, err := other.Exec(`INSERT INTO competing_writes VALUES (?)`, i); err != nil {
				errs <- err
				return
			}
		}
	}()
	go func() {
		defer wg.Done()
		<-start
		for i := 0; i < 200; i++ {
			fresh, err := s.RecordCompletedUplink(ctx, "tenant", "id", fmt.Sprint(i), "notify", time.Now())
			if err != nil {
				errs <- err
				return
			}
			if !fresh {
				errs <- fmt.Errorf("receipt %d not fresh", i)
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
