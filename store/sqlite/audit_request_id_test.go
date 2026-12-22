package sqlite_test

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/fiumaralabs/lwm2m/apiv1"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
)

func TestAuditRequestIDMigrationAndRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.db")
	d, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = d.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	// Recreate the pre-migration audit table, retaining an old JSON entry.
	_, err = db.Exec(`DROP TABLE audit_log; CREATE TABLE audit_log (sequence INTEGER PRIMARY KEY AUTOINCREMENT, tenant TEXT NOT NULL, body TEXT NOT NULL); CREATE INDEX audit_log_tenant_sequence ON audit_log(tenant, sequence); INSERT INTO audit_log(tenant,body) VALUES('t','{"id":"old"}')`)
	if err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	d, err = sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := d.Audit().List("t")
	if err != nil || len(entries) != 1 || entries[0].RequestID != "" {
		t.Fatalf("old entry: %+v %v", entries, err)
	}
	if err = d.Audit().Append("t", apiv1.AuditEntry{ID: "new", RequestID: "abc-123"}); err != nil {
		t.Fatal(err)
	}
	if err = d.Close(); err != nil {
		t.Fatal(err)
	}
	d, err = sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	entries, err = d.Audit().List("t")
	if err != nil || len(entries) != 2 || entries[0].RequestID != "" || entries[1].RequestID != "abc-123" {
		t.Fatalf("restart: %+v %v", entries, err)
	}
	db, err = sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var id string
	if err = db.QueryRow(`SELECT request_id FROM audit_log WHERE tenant='t' ORDER BY sequence DESC LIMIT 1`).Scan(&id); err != nil || id != "abc-123" {
		t.Fatalf("migrated column: %q %v", id, err)
	}
}
