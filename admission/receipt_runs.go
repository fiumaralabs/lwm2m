package admission

import (
	"context"
	"database/sql"
	_ "embed"
	"time"
)

//go:embed 044_receipt_run_highwater.sql
var receiptRunHighWaterMigration string

// ReceiptRun identifies one store run. Only one process may own a database run
// at a time; opening another run treats any previous open run as unclean.
type ReceiptRun struct {
	db    *sql.DB
	id    int64
	floor time.Time
}

// Floor is the initial durable bound for the new run.
func (r *ReceiptRun) Floor() time.Time { return r.floor }

// ReserveUplinkTime persists a bound before timestamps within it are issued.
func (s *SQLiteBindingStore) ReserveUplinkTime(at time.Time) (time.Time, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	var ns int64
	err := s.db.QueryRowContext(ctx, `UPDATE admission_receipt_runs SET high_water_ns=MAX(high_water_ns,?) WHERE closed=0 RETURNING high_water_ns`, at.UnixNano()).Scan(&ns)
	if err != nil {
		return time.Time{}, err
	}
	return time.Unix(0, ns).UTC(), nil
}

func migrateReceiptRuns(db *sql.DB) error {
	_, err := db.Exec(`CREATE TABLE IF NOT EXISTS admission_receipt_runs (
 id INTEGER PRIMARY KEY AUTOINCREMENT, started_ns INTEGER NOT NULL, closed INTEGER NOT NULL DEFAULT 0);
 CREATE TABLE IF NOT EXISTS admission_receipt_run_tenants (
 run_id INTEGER NOT NULL, tenant_id TEXT NOT NULL, PRIMARY KEY(run_id, tenant_id));
 CREATE TRIGGER IF NOT EXISTS admission_receipt_run_insert AFTER INSERT ON admission_uplink_receipts BEGIN
 INSERT OR IGNORE INTO admission_receipt_run_tenants SELECT id, NEW.tenant_id FROM admission_receipt_runs WHERE closed=0;
 END;
 CREATE TRIGGER IF NOT EXISTS admission_receipt_run_update AFTER UPDATE ON admission_uplink_receipts BEGIN
 INSERT OR IGNORE INTO admission_receipt_run_tenants SELECT id, NEW.tenant_id FROM admission_receipt_runs WHERE closed=0;
 END`)
	if err != nil {
		return err
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.Exec(`UPDATE admission_receipt_runs SET closed=closed WHERE 0`); err != nil {
		return err
	}
	var exists int
	if err = tx.QueryRow(`SELECT count(*) FROM pragma_table_info('admission_receipt_runs') WHERE name='high_water_ns'`).Scan(&exists); err != nil {
		return err
	}
	if exists == 0 {
		if _, err = tx.Exec(receiptRunHighWaterMigration); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// OpenRun atomically recovers abandoned runs and opens a new one. Recovery
// conservatively covers all tenants from each abandoned run's start.
func (s *SQLiteBindingStore) OpenRun(ctx context.Context) (*ReceiptRun, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	// Obtain the SQLite write lock before inspecting open runs.
	if _, err = tx.ExecContext(ctx, `UPDATE admission_receipt_runs SET closed=closed WHERE 0`); err != nil {
		return nil, err
	}
	now := time.Now().UTC().UnixNano()
	// The empty tenant ID is reserved for run-wide gaps; public writes reject it.
	if _, err = tx.ExecContext(ctx, `INSERT OR IGNORE INTO admission_receipt_gaps(tenant_id,from_ns,to_ns,reason)
 SELECT '',started_ns,MAX(started_ns,?,high_water_ns), 'unclean_shutdown' FROM admission_receipt_runs WHERE closed=0`, now); err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT OR IGNORE INTO admission_receipt_gaps(tenant_id,from_ns,to_ns,reason)
 SELECT t.tenant_id,r.started_ns,MAX(r.started_ns,?,r.high_water_ns), 'unclean_shutdown'
 FROM admission_receipt_runs r JOIN admission_receipt_run_tenants t ON t.run_id=r.id WHERE r.closed=0`, now); err != nil {
		return nil, err
	}
	// The reservation bounds coverage, not issuance. Advancing issuance to the
	// reservation end would expire valid exchanges before their 247s lifetime.
	// Seed the bound with retained receipt times in this transaction. The daemon
	// uses that same maximum as its clock floor after a wall-clock rollback.
	var floor int64
	if err = tx.QueryRowContext(ctx, `SELECT MAX(?, COALESCE((SELECT MAX(started_ns) FROM admission_receipt_runs WHERE closed=0), ?), COALESCE((SELECT MAX(accepted_at) FROM admission_uplink_receipts), ?))`, now, now, now).Scan(&floor); err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE admission_receipt_runs SET closed=1 WHERE closed=0`); err != nil {
		return nil, err
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO admission_receipt_runs(started_ns,high_water_ns) VALUES(?,?)`, now, floor)
	if err != nil {
		return nil, err
	}
	id, err := result.LastInsertId()
	if err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return &ReceiptRun{db: s.db, id: id, floor: time.Unix(0, floor).UTC()}, nil
}

// CloseRun marks this run clean. Repeated calls are harmless and cannot close a
// later run, including after this run was recovered by another store handle.
func (r *ReceiptRun) CloseRun(ctx context.Context) error {
	_, err := r.db.ExecContext(ctx, `UPDATE admission_receipt_runs SET closed=1 WHERE id=?`, r.id)
	return err
}
