package sqlite_test

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/store/sqlite"
)

func TestOpenWaitsForConcurrentWriterDuringMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db.sqlite")
	initial, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := initial.Close(); err != nil {
		t.Fatal(err)
	}
	lock, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	lock.SetMaxOpenConns(1)
	if _, err := lock.Exec("BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	defer lock.Exec("ROLLBACK")
	result := make(chan error, 1)
	go func() {
		db, err := sqlite.Open(path)
		if err == nil {
			err = db.Close()
		}
		result <- err
	}()
	select {
	case err := <-result:
		t.Fatalf("open returned while writer held lock: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	if _, err := lock.Exec("COMMIT"); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-result:
		if err != nil {
			t.Fatalf("open after writer release: %v", err)
		}
	case <-time.After(7 * time.Second):
		t.Fatal("open did not finish after writer release")
	}
}
