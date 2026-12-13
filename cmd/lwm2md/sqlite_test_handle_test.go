package main

import (
	"database/sql"
	"net/url"
	"path/filepath"
	"testing"
	"time"
)

// sqliteTestDSN sets the timeout on every connection, including replacements.
func sqliteTestDSN(path string) string {
	u := url.URL{Scheme: "file", Path: path, RawQuery: "_pragma=busy_timeout%285000%29"}
	return u.String()
}

func TestSQLiteTestHandleWaitsForWriter(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test db.sqlite")
	writer, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	if _, err := writer.Exec("CREATE TABLE sample (n INTEGER); BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	defer writer.Exec("ROLLBACK")

	reader, err := sql.Open("sqlite", sqliteTestDSN(path))
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	result := make(chan error, 1)
	go func() { _, err := reader.Exec("INSERT INTO sample VALUES (1)"); result <- err }()
	select {
	case err := <-result:
		t.Fatalf("write did not wait for the lock: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	if _, err := writer.Exec("COMMIT"); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(6 * time.Second):
		t.Fatal("write did not resume after lock release")
	}
}
