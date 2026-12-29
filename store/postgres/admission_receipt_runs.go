package postgres

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/fiumaralabs/lwm2m/admission"
)

// AdmissionReceiptRun identifies one store run. Only one process may own a
// database run at a time; opening another treats any open run as unclean.
type AdmissionReceiptRun struct {
	store *AdmissionStore
	id    int64
}

// BeginReceiptEffect prevents clean shutdown until the caller has recorded the
// receipt or published the failure. It must precede any effect or lock wait.
func (s *AdmissionStore) BeginReceiptEffect() (func(), error) {
	for {
		n := s.uplink.effects.Load()
		if n < 0 {
			return nil, errors.New("admission: receipt run closed")
		}
		if s.uplink.effects.CompareAndSwap(n, n+1) {
			return func() { s.uplink.effects.Add(-1) }, nil
		}
	}
}

// AdvanceReceiptRun durably covers an accepted time before its effect can run.
func (s *AdmissionStore) AdvanceReceiptRun(ctx context.Context, at time.Time) error {
	if !validGapInterval(at, at) {
		return errors.New("admission: invalid receipt time")
	}
	done, err := s.BeginReceiptEffect()
	if err != nil {
		return err
	}
	defer done()
	if err = s.uplink.lock(ctx); err != nil {
		return err
	}
	defer s.uplink.mu.Unlock()
	result, err := execReadCommitted(ctx, s.db, `UPDATE admission_receipt_runs SET started_ns=LEAST(started_ns,$1),high_water_ns=GREATEST(high_water_ns,$1) WHERE closed=0`, at.UnixNano())
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return errors.New("admission: no open receipt run")
	}
	return nil
}

func raiseRunHighWater(ctx context.Context, tx *sql.Tx, ns int64) error {
	_, err := tx.ExecContext(ctx, `UPDATE admission_receipt_runs SET high_water_ns=GREATEST(high_water_ns,$1) WHERE closed=0`, ns)
	return err
}

// OpenRun atomically recovers abandoned runs and opens a new one. Recovery
// conservatively covers all tenants from one deduplication window before each
// abandoned run's start, since a retransmission may upgrade an older receipt.
// Timestamps issued while the database was unreachable have no durable witness
// and are outside this guarantee.
func (s *AdmissionStore) OpenRun(ctx context.Context) (*AdmissionReceiptRun, error) {
	if err := s.uplink.lock(ctx); err != nil {
		return nil, err
	}
	defer s.uplink.mu.Unlock()
	previous := s.uplink.effects.Load()
	if previous != -1 && (previous != 0 || !s.uplink.effects.CompareAndSwap(0, -1)) {
		return nil, admission.ErrReceiptRunBusy
	}
	id, err := s.openRun(ctx)
	if err != nil {
		s.uplink.effects.Store(previous)
		return nil, err
	}
	s.uplink.runID = id
	s.uplink.effects.Store(0)
	return &AdmissionReceiptRun{store: s, id: id}, nil
}

func (s *AdmissionStore) openRun(ctx context.Context) (id int64, err error) {
	tx, err := beginReadCommitted(ctx, s.db)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if err = lockUplinkStream(ctx, tx); err != nil {
		return 0, err
	}
	// Wait for concurrent advances, so recovery reads their final coverage and
	// later ones find the run closed.
	if _, err = tx.ExecContext(ctx, `SELECT 1 FROM admission_receipt_runs WHERE closed=0 FOR UPDATE`); err != nil {
		return 0, err
	}
	now := time.Now().UnixNano()
	// The empty tenant ID is reserved for run-wide gaps; public writes reject it.
	if _, err = tx.ExecContext(ctx, `INSERT INTO admission_receipt_gaps (tenant_id,from_ns,to_ns,reason)
 SELECT t.tenant_id,GREATEST(r.started_ns::numeric-$1::bigint,-9223372036854775808)::bigint,GREATEST(r.started_ns,$2::bigint,r.high_water_ns),'unclean_shutdown'
 FROM admission_receipt_runs r CROSS JOIN LATERAL (SELECT '' AS tenant_id UNION SELECT tenant_id FROM admission_receipt_run_tenants WHERE run_id=r.id) t
 WHERE r.closed=0 ON CONFLICT DO NOTHING`, int64(admission.ReceiptDedupWindow), now); err != nil {
		return 0, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE admission_receipt_runs SET closed=1 WHERE closed=0`); err != nil {
		return 0, err
	}
	if err = tx.QueryRowContext(ctx, `INSERT INTO admission_receipt_runs (started_ns) VALUES ($1) RETURNING id`, now).Scan(&id); err != nil {
		return 0, err
	}
	return id, tx.Commit()
}

// CloseRunIfNoPending leaves the run open for recovery if failures remain.
func (r *AdmissionReceiptRun) CloseRunIfNoPending(ctx context.Context) error { return r.CloseRun(ctx) }

// CloseRun marks this run clean only when no receipt work can be lost.
// Repeated and stale calls cannot close a later run.
func (r *AdmissionReceiptRun) CloseRun(ctx context.Context) error {
	u := &r.store.uplink
	if err := u.lock(ctx); err != nil {
		return err
	}
	defer u.mu.Unlock()
	if r.id != u.runID || u.effects.Load() == -1 {
		return nil
	}
	if !u.effects.CompareAndSwap(0, -1) {
		return admission.ErrReceiptRunBusy
	}
	if r.store.HasPendingReceiptGaps() {
		u.effects.Store(0)
		return admission.ErrReceiptRunBusy
	}
	if _, err := execReadCommitted(ctx, r.store.db, `UPDATE admission_receipt_runs SET closed=1 WHERE id=$1`, r.id); err != nil {
		u.effects.Store(0)
		return err
	}
	return nil
}
