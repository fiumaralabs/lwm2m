package postgres_test

import (
	"context"
	"testing"

	"github.com/fiumaralabs/lwm2m/store/postgres"
	"github.com/jackc/pgx/v5"
)

func TestAdmissionSchemaMigration(t *testing.T) {
	dsn := testDSN(t)
	db, err := postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	for _, name := range []string{"admission_exchange_bindings", "admission_receipts", "admission_identities", "admission_stable_identities", "admission_pending_exchanges", "admission_uplink_receipts", "admission_uplink_stream", "admission_uplink_floors", "admission_receipt_gaps", "admission_receipt_runs", "admission_receipt_run_tenants", "admission_receipt_upgrade_cursors"} {
		var exists bool
		if err := conn.QueryRow(context.Background(), `SELECT to_regclass($1) IS NOT NULL`, name).Scan(&exists); err != nil {
			t.Fatal(err)
		}
		if !exists {
			t.Errorf("missing table %s", name)
		}
	}
}
