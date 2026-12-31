package postgres_test

import (
	"context"
	"database/sql"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/store/postgres"
)

// repeatableReadDefault makes every session opened from the test DSN default to
// REPEATABLE READ, as an operator's database or role setting would.
func repeatableReadDefault(t *testing.T) {
	t.Helper()
	dsn := os.Getenv("LWM2M_POSTGRES_TEST_DSN")
	if dsn == "" {
		t.Skip("LWM2M_POSTGRES_TEST_DSN is unset")
	}
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		u, err := url.Parse(dsn)
		if err != nil {
			t.Fatal("invalid PostgreSQL DSN")
		}
		q := u.Query()
		q.Set("default_transaction_isolation", "repeatable read")
		u.RawQuery = strings.ReplaceAll(q.Encode(), "+", "%20") // pgx reads + literally, as libpq does
		dsn = u.String()
	} else {
		dsn += " default_transaction_isolation='repeatable read'"
	}
	t.Setenv("LWM2M_POSTGRES_TEST_DSN", dsn)
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var level string
	if err := db.QueryRow(`SHOW transaction_isolation`).Scan(&level); err != nil || level != "repeatable read" {
		t.Fatalf("session default: %q %v", level, err)
	}
}

// The admission locks only order readers after writers when each statement takes
// a new snapshot, so the stores must not inherit the session's isolation level.
func TestAdmissionIgnoresRepeatableReadDefault(t *testing.T) {
	repeatableReadDefault(t)
	for _, test := range []struct {
		name string
		run  func(*testing.T)
	}{
		{"CommitContract", TestAdmissionCommitContract},
		{"GrandfatherConcurrentOrder", TestAdmissionGrandfatherConcurrentOrder},
		{"SavePendingWaitsForCommit", TestAdmissionSavePendingWaitsForCommit},
		{"CommitWaitsForSavePending", TestAdmissionCommitWaitsForSavePending},
		{"UplinkConcurrentDuplicate", TestAdmissionUplinkConcurrentDuplicate},
		{"UplinkIDsCommitInOrder", TestAdmissionUplinkIDsCommitInOrder},
		{"ReceiptRunRecoveryWaitsForAdvance", TestAdmissionReceiptRunRecoveryWaitsForAdvance},
	} {
		t.Run(test.name, test.run)
	}
}

// Single statements wait on a row or key held by another process. Under
// REPEATABLE READ they fail with SQLSTATE 40001 once that process commits.
func TestAdmissionStatementsIgnoreRepeatableReadDefault(t *testing.T) {
	repeatableReadDefault(t)
	ctx, at := context.Background(), time.Unix(1700000000, 0).UTC()
	const seedPending = `INSERT INTO notify_pending_receipts(tenant,endpoint,exchange,accepted_ns) VALUES('a','e','x',1700000000000000000)`
	for _, test := range []struct {
		name, seed, hold string
		run              func(*postgres.DB, *postgres.AdmissionStore, *postgres.AdmissionReceiptRun) error
	}{
		{"AdvanceReceiptRun", "", `UPDATE admission_receipt_runs SET high_water_ns=high_water_ns+1`, func(_ *postgres.DB, s *postgres.AdmissionStore, _ *postgres.AdmissionReceiptRun) error {
			return s.AdvanceReceiptRun(ctx, at)
		}},
		{"CloseRun", "", `UPDATE admission_receipt_runs SET high_water_ns=high_water_ns+1`, func(_ *postgres.DB, _ *postgres.AdmissionStore, r *postgres.AdmissionReceiptRun) error {
			return r.CloseRun(ctx)
		}},
		{"RecordReceiptGap", "", `INSERT INTO admission_receipt_gaps(tenant_id,from_ns,to_ns,reason) VALUES('a',1700000000000000000,1700000000000000000,'r')`, func(_ *postgres.DB, s *postgres.AdmissionStore, _ *postgres.AdmissionReceiptRun) error {
			return s.RecordReceiptGap(ctx, "a", at, at, "r")
		}},
		{"SetUplinkRetentionFloor", "", `INSERT INTO admission_uplink_floors(tenant_id,floor) VALUES('a',1)`, func(_ *postgres.DB, s *postgres.AdmissionStore, _ *postgres.AdmissionReceiptRun) error {
			return s.SetUplinkRetentionFloor(ctx, "a", 2)
		}},
		{"AdvanceUplinkWatermark", "", `INSERT INTO uplink_watermark(id,start_ns,watermark_ns) VALUES(1,1,1)`, func(db *postgres.DB, _ *postgres.AdmissionStore, _ *postgres.AdmissionReceiptRun) error {
			return db.Devices().AdvanceUplinkWatermark(ctx, at)
		}},
		{"PendingUplink", "", seedPending, func(db *postgres.DB, _ *postgres.AdmissionStore, _ *postgres.AdmissionReceiptRun) error {
			_, err := db.Registrations().(*postgres.Registrations).PendingUplink(ctx, "a", "e", "x", at)
			return err
		}},
		{"CompletePendingUplink", seedPending, `UPDATE notify_pending_receipts SET accepted_ns=accepted_ns`, func(db *postgres.DB, _ *postgres.AdmissionStore, _ *postgres.AdmissionReceiptRun) error {
			return db.Registrations().(*postgres.Registrations).CompletePendingUplink(ctx, "a", "e", "x", at)
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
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
			s := postgres.NewAdmissionStore(db)
			run, err := s.OpenRun(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if test.seed != "" {
				mustExec(t, raw, test.seed)
			}
			tx, err := raw.Begin()
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			mustExec(t, tx, test.hold)
			done := make(chan error, 1)
			go func() { done <- test.run(db, s, run) }()
			waitBlockedBy(t, tx)
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		})
	}
}
