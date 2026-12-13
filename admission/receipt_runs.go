package admission

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"time"
)

// ErrReceiptRunBusy means shutdown must leave the run open for recovery.
var ErrReceiptRunBusy = errors.New("admission: receipt run has pending or in-flight work")

// BeginReceiptEffect prevents clean shutdown until the caller has recorded the
// receipt or published the failure. It must precede any effect or lock wait.
func (s *SQLiteBindingStore) BeginReceiptEffect() (func(), error) {
	for {
		n := s.receiptEffects.Load()
		if n < 0 {
			return nil, errors.New("admission: receipt run closed")
		}
		if s.receiptEffects.CompareAndSwap(n, n+1) {
			return func() { s.receiptEffects.Add(-1) }, nil
		}
	}
}

//go:embed 044_receipt_run_highwater.sql
var receiptRunHighWaterMigration string

// ReceiptRun identifies one store run. Only one process may own a database run
// at a time; opening another run treats any previous open run as unclean.
type ReceiptRun struct {
	db    *sql.DB
	id    int64
	store *SQLiteBindingStore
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
// conservatively covers all tenants from one deduplication window before each
// abandoned run's start, since a retransmission may upgrade an older receipt.
// Fail-open timestamps issued while the store could neither be read nor written
// have no durable witness and are outside this recovery guarantee.
func (s *SQLiteBindingStore) OpenRun(ctx context.Context) (*ReceiptRun, error) {
	if err := lockPending(ctx, &s.mu); err != nil {
		return nil, err
	}
	defer s.mu.Unlock()
	previous := s.receiptEffects.Load()
	if previous != -1 && (previous != 0 || !s.receiptEffects.CompareAndSwap(0, -1)) {
		return nil, ErrReceiptRunBusy
	}
	opened := false
	defer func() {
		if !opened {
			s.receiptEffects.Store(previous)
		}
	}()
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
 SELECT '',CASE WHEN started_ns < (-9223372036854775807 - 1) + ? THEN (-9223372036854775807 - 1) ELSE started_ns - ? END,MAX(started_ns,?,high_water_ns), 'unclean_shutdown' FROM admission_receipt_runs WHERE closed=0`, int64(ReceiptDedupWindow), int64(ReceiptDedupWindow), now); err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT OR IGNORE INTO admission_receipt_gaps(tenant_id,from_ns,to_ns,reason)
 SELECT t.tenant_id,CASE WHEN r.started_ns < (-9223372036854775807 - 1) + ? THEN (-9223372036854775807 - 1) ELSE r.started_ns - ? END,MAX(r.started_ns,?,r.high_water_ns), 'unclean_shutdown'
 FROM admission_receipt_runs r JOIN admission_receipt_run_tenants t ON t.run_id=r.id WHERE r.closed=0`, int64(ReceiptDedupWindow), int64(ReceiptDedupWindow), now); err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE admission_receipt_runs SET closed=1 WHERE closed=0`); err != nil {
		return nil, err
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO admission_receipt_runs(started_ns) VALUES(?)`, now)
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
	s.receiptRunID = id
	s.receiptEffects.Store(0)
	opened = true
	return &ReceiptRun{db: s.db, id: id, store: s}, nil
}

// CloseRunIfNoPending leaves the run open for recovery if failures remain.
// AdvanceReceiptRun uses the same lock, so a later publication fails closed.
func (r *ReceiptRun) CloseRunIfNoPending(ctx context.Context) error {
	return r.CloseRun(ctx)
}

// CloseRun marks this run clean only when no receipt work can be lost.
// Repeated and stale calls cannot close a later run.
func (r *ReceiptRun) CloseRun(ctx context.Context) error {
	if err := lockPending(ctx, &r.store.mu); err != nil {
		return err
	}
	defer r.store.mu.Unlock()
	if r.id != r.store.receiptRunID || r.store.receiptEffects.Load() == -1 {
		return nil
	}
	if !r.store.receiptEffects.CompareAndSwap(0, -1) {
		return ErrReceiptRunBusy
	}
	if r.store.HasPendingReceiptGaps() {
		r.store.receiptEffects.Store(0)
		return ErrReceiptRunBusy
	}
	if _, err := r.db.ExecContext(ctx, `UPDATE admission_receipt_runs SET closed=1 WHERE id=?`, r.id); err != nil {
		r.store.receiptEffects.Store(0)
		return err
	}
	return nil
}
