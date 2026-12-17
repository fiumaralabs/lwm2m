package sqlite_test

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/store/sqlite"
)

func openMigrationWriter(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec("PRAGMA busy_timeout=5000"); err != nil {
		db.Close()
		t.Fatal(err)
	}
	return db
}

func TestMigrationWriterCommitWaitsForReader(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db.sqlite")
	writer := openMigrationWriter(t, path)
	defer writer.Close()
	if _, err := writer.Exec("CREATE TABLE fixture (id INTEGER)"); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Exec("BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	defer writer.Exec("ROLLBACK")
	reader, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	reader.SetMaxOpenConns(1)
	if _, err := reader.Exec("BEGIN"); err != nil {
		t.Fatal(err)
	}
	defer reader.Exec("ROLLBACK")
	var count int
	if err := reader.QueryRow("SELECT count(*) FROM fixture").Scan(&count); err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() {
		_, err := writer.Exec("COMMIT")
		result <- err
	}()
	select {
	case err := <-result:
		t.Fatalf("writer commit returned while reader held lock: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	if _, err := reader.Exec("COMMIT"); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-result:
		if err != nil {
			t.Fatalf("writer commit after reader release: %v", err)
		}
	case <-time.After(7 * time.Second):
		t.Fatal("writer commit did not finish after reader release")
	}
}

func TestOpenWaitsForConcurrentWriterDuringMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db.sqlite")
	initial, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := initial.Close(); err != nil {
		t.Fatal(err)
	}
	lock := openMigrationWriter(t, path)
	defer lock.Close()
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
