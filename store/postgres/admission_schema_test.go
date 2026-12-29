package postgres_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/admission"
	"github.com/fiumaralabs/lwm2m/store/postgres"
)

// admissionColumn holds the column properties both databases must agree on.
type admissionColumn struct {
	Type       string
	Nullable   bool
	PrimaryKey int // 1-based position in the primary key, or 0
	Default    bool
}

// TestAdmissionSchemaMigration compares every admission column with the schema
// the SQLite store creates, so a column added there cannot be missed here.
func TestAdmissionSchemaMigration(t *testing.T) {
	got := postgresAdmissionColumns(t)
	want := sqliteAdmissionColumns(t)
	for name, w := range want {
		g, ok := got[name]
		if !ok {
			t.Errorf("missing column %s", name)
		} else if g != w {
			t.Errorf("column %s: PostgreSQL %+v, SQLite %+v", name, g, w)
		}
	}
	for name := range got {
		if _, ok := want[name]; !ok {
			t.Errorf("column %s does not exist in SQLite", name)
		}
	}
}

func sqliteAdmissionColumns(t *testing.T) map[string]admissionColumn {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "admission.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s, err := admission.NewSQLiteBindingStoreDB(db)
	if err != nil {
		t.Fatal(err)
	}
	// SQLite creates the upgrade cursor table with the first completed uplink.
	ctx := context.Background()
	if err := s.GrandfatherIdentities(ctx, "tenant", []string{"identity"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RecordCompletedUplink(ctx, "tenant", "identity", "exchange", "send", time.Now()); err != nil {
		t.Fatal(err)
	}
	return readAdmissionColumns(t, db, `SELECT m.name, c.name,
		CASE c.type WHEN 'INTEGER' THEN 'integer' WHEN 'TEXT' THEN 'text' WHEN 'BLOB' THEN 'bytes' ELSE c.type END,
		c."notnull" = 0 AND c.pk = 0, c.pk, c.dflt_value IS NOT NULL
		FROM sqlite_master m JOIN pragma_table_info(m.name) c
		WHERE m.type = 'table' AND m.name LIKE 'admission\_%' ESCAPE '\'`)
}

func postgresAdmissionColumns(t *testing.T) map[string]admissionColumn {
	t.Helper()
	dsn := testDSN(t)
	db, err := postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	raw, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	return readAdmissionColumns(t, raw, `SELECT c.table_name, c.column_name,
		CASE c.data_type WHEN 'bigint' THEN 'integer' WHEN 'bytea' THEN 'bytes' ELSE c.data_type END,
		c.is_nullable = 'YES',
		COALESCE((SELECT k.ordinal_position FROM information_schema.table_constraints p
			JOIN information_schema.key_column_usage k USING (constraint_schema, constraint_name, table_name)
			WHERE p.constraint_type = 'PRIMARY KEY' AND p.table_schema = c.table_schema
			AND p.table_name = c.table_name AND k.column_name = c.column_name), 0),
		c.column_default IS NOT NULL
		FROM information_schema.columns c
		WHERE c.table_schema = current_schema() AND c.table_name LIKE 'admission\_%'`)
}

func readAdmissionColumns(t *testing.T, db *sql.DB, query string) map[string]admissionColumn {
	t.Helper()
	rows, err := db.Query(query)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	columns := map[string]admissionColumn{}
	for rows.Next() {
		var table, name string
		var c admissionColumn
		if err := rows.Scan(&table, &name, &c.Type, &c.Nullable, &c.PrimaryKey, &c.Default); err != nil {
			t.Fatal(err)
		}
		columns[table+"."+name] = c
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(columns) == 0 {
		t.Fatal("no admission columns found")
	}
	return columns
}
