package sqlite

import (
	"database/sql"
	_ "embed"
)

//go:embed 044_audit_request_id.sql
var auditRequestIDMigration string

// Schema versions 24 and 25 remain reserved, so detect this additive column.
func migrateAuditRequestID(tx *sql.Tx) error {
	rows, err := tx.Query("PRAGMA table_info(audit_log)")
	if err != nil {
		return err
	}
	found := false
	for rows.Next() {
		var cid, notnull, pk int
		var name, typ string
		var defaultValue any
		if err := rows.Scan(&cid, &name, &typ, &notnull, &defaultValue, &pk); err != nil {
			rows.Close()
			return err
		}
		found = found || name == "request_id"
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if !found {
		_, err = tx.Exec(auditRequestIDMigration)
	}
	return err
}
