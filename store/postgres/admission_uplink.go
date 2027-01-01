package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/fiumaralabs/lwm2m/admission"
	"github.com/fiumaralabs/lwm2m/internal/receipttesthook"
)

// admissionUplinkState is the process-local part of receipt tracking.
type admissionUplinkState struct {
	mu          sync.Mutex
	pendingGaps atomic.Pointer[map[string]admission.ReceiptGap] // immutable snapshots
	effects     atomic.Int64                                    // in-flight effects, or -1 when closed
	runID       int64                                           // protected by mu
}

// lock acquires mu without outliving ctx.
func (u *admissionUplinkState) lock(ctx context.Context) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if u.mu.TryLock() {
			return nil
		}
		timer := time.NewTimer(time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

// lockUplinkStream serializes receipt writers across processes. Identity values
// are allocated before commit, so without it a lower ID could become visible
// after a reader's cursor has passed it.
func lockUplinkStream(ctx context.Context, tx *poolTx) error {
	_, err := tx.ExecContext(ctx, `SELECT 1 FROM admission_uplink_stream WHERE id=1 FOR UPDATE`)
	return err
}

// HasUplink reports a previously completed exchange within its lifetime.
func (s *AdmissionStore) HasUplink(ctx context.Context, tenant, identity, exchange string, at time.Time) (bool, error) {
	if exchange == "" {
		return false, nil
	}
	return hasUplink(ctx, s.db, tenant, identity, exchange, "effect_completed", at)
}

func hasUplink(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *poolRow
}, tenant, identity, exchange, kind string, at time.Time) (bool, error) {
	var found bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM admission_uplink_receipts WHERE tenant_id=$1 AND identity_id=$2 AND exchange_key=$3 AND COALESCE(first_accepted_at,accepted_at)>$4 AND kind=$5)`, tenant, identity, exchange, at.Add(-admission.ReceiptDedupWindow).UnixNano(), kind).Scan(&found)
	return found, err
}

// RecordUplink commits acceptance evidence and reports whether it was new.
// Empty exchange keys are intentionally not deduplicated.
func (s *AdmissionStore) RecordUplink(ctx context.Context, tenant, identity, exchange, operation string, at time.Time) (bool, error) {
	return s.recordUplink(ctx, tenant, identity, exchange, operation, at, time.Time{}, "existing_admission", 0)
}

// RecordCompletedUplink records an effect that has already run.
func (s *AdmissionStore) RecordCompletedUplink(ctx context.Context, tenant, identity, exchange, operation string, at time.Time) (bool, error) {
	return s.recordUplink(ctx, tenant, identity, exchange, operation, at, time.Time{}, "effect_completed", 0)
}

// RecordCompletedUplinkAtFirstAcceptance keeps dedup expiry independent of coverage time.
func (s *AdmissionStore) RecordCompletedUplinkAtFirstAcceptance(ctx context.Context, tenant, identity, exchange, operation string, at, firstAccepted time.Time) (bool, error) {
	return s.recordUplink(ctx, tenant, identity, exchange, operation, at, firstAccepted, "effect_completed", 0)
}

// RecordCompletedUplinkBytes records the accepted application payload length.
// A zero firstAccepted uses the ordinary acceptance timestamp.
func (s *AdmissionStore) RecordCompletedUplinkBytes(ctx context.Context, tenant, identity, exchange, operation string, at, firstAccepted time.Time, payloadBytes int) (bool, error) {
	return s.recordUplink(ctx, tenant, identity, exchange, operation, at, firstAccepted, "effect_completed", payloadBytes)
}

func (s *AdmissionStore) recordUplink(ctx context.Context, tenant, identity, exchange, operation string, at, firstAccepted time.Time, kind string, payloadBytes int) (fresh bool, resultErr error) {
	stage := "validate"
	defer func() {
		if resultErr != nil {
			resultErr = fmt.Errorf("admission: record uplink %s: %w", stage, resultErr)
		}
	}()
	if tenant == "" || identity == "" || payloadBytes < 0 || (operation != "send" && operation != "notify") {
		return false, errors.New("admission: invalid uplink receipt")
	}
	done, err := s.BeginReceiptEffect()
	if err != nil {
		return false, err
	}
	defer done()
	rejectedPreRun := false
	publishFailure := func() {
		if resultErr != nil && !rejectedPreRun && validGapInterval(at, at) {
			s.addPendingGaps(map[string]admission.ReceiptGap{tenant: {From: at, To: at, Reason: "receipt_write_failed"}})
		}
	}
	stage = "acquire store lock"
	if err := s.uplink.lock(ctx); err != nil {
		defer publishFailure()
		return false, err
	}
	defer s.uplink.mu.Unlock()
	defer publishFailure()
	stage = "begin transaction"
	tx, err := beginReadCommitted(ctx, s.db)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	stage = "acquire write reservation"
	if err = lockUplinkStream(ctx, tx); err != nil {
		return false, err
	}
	// Recovery covers an open run from its durable start less the dedup
	// window. Older writes must first advance the run, before any effect.
	stage = "read run coverage"
	var start sql.NullInt64
	if err = tx.QueryRowContext(ctx, `SELECT MIN(started_ns) FROM admission_receipt_runs WHERE closed=0`).Scan(&start); err != nil {
		return false, err
	}
	if start.Valid && at.Before(time.Unix(0, start.Int64).Add(-admission.ReceiptDedupWindow)) {
		rejectedPreRun = true
		return false, errors.New("admission: receipt predates durable run coverage")
	}
	stage = "check identity"
	var admitted bool
	if err = tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM admission_stable_identities WHERE tenant_id=$1 AND identity_id=$2)`, tenant, identity).Scan(&admitted); err != nil {
		return false, err
	}
	if !admitted {
		return false, errors.New("admission: identity not admitted")
	}
	stage = "write receipt and commit"
	upgraded := false
	if exchange != "" {
		seen, err := hasUplink(ctx, tx, tenant, identity, exchange, kind, at)
		if err != nil || seen {
			return false, err
		}
		if kind == "effect_completed" {
			if upgraded, err = upgradeUplink(ctx, tx, tenant, identity, exchange, at, firstAccepted, payloadBytes); err != nil {
				return false, err
			}
		}
	}
	if !upgraded {
		if firstAccepted.IsZero() {
			firstAccepted = at
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO admission_uplink_receipts (tenant_id,identity_id,exchange_key,operation,accepted_at,kind,first_accepted_at,receipt_id,payload_bytes) VALUES ($1,$2,$3,$4,$5,$6,$7,replace(gen_random_uuid()::text,'-',''),$8)`, tenant, identity, exchange, operation, at.UnixNano(), kind, firstAccepted.UnixNano(), payloadBytes); err != nil {
			return false, err
		}
	}
	// SQLite attributes the tenant to the open run with triggers.
	if _, err = tx.ExecContext(ctx, `INSERT INTO admission_receipt_run_tenants (run_id,tenant_id) SELECT id,$1 FROM admission_receipt_runs WHERE closed=0 ON CONFLICT DO NOTHING`, tenant); err != nil {
		return false, err
	}
	if err = raiseRunHighWater(ctx, tx, at.UnixNano()); err != nil {
		return false, err
	}
	pending := s.uplink.pendingGaps.Load()
	if err = writePendingGaps(ctx, tx, pending); err != nil {
		return false, err
	}
	if err = tx.Commit(); err != nil {
		return false, err
	}
	if receipttesthook.AfterReceiptCommit != nil {
		receipttesthook.AfterReceiptCommit()
	}
	if pending != nil {
		s.uplink.pendingGaps.CompareAndSwap(pending, nil)
	}
	// A failure can be published while Commit runs; persist it before
	// acknowledging this receipt.
	return true, s.flushPendingGaps(ctx)
}

// upgradeUplink replaces the newest live acceptance with a completed receipt.
// It keeps the receipt ID, takes a new feed position and remembers the old one.
func upgradeUplink(ctx context.Context, tx *poolTx, tenant, identity, exchange string, at, firstAccepted time.Time, payloadBytes int) (bool, error) {
	var accepted, first sql.NullInt64 // NULL keeps the original acceptance time
	if !firstAccepted.IsZero() {
		accepted = sql.NullInt64{Int64: at.UnixNano(), Valid: true}
		first = sql.NullInt64{Int64: firstAccepted.UnixNano(), Valid: true}
	}
	result, err := tx.ExecContext(ctx, `WITH old AS (
 DELETE FROM admission_uplink_receipts WHERE id=(SELECT id FROM admission_uplink_receipts WHERE tenant_id=$1 AND identity_id=$2 AND exchange_key=$3 AND accepted_at>$4 AND kind='existing_admission' ORDER BY accepted_at DESC,id DESC LIMIT 1) RETURNING *
), moved AS (INSERT INTO admission_receipt_upgrade_cursors (tenant_id,id) SELECT tenant_id,id FROM old)
INSERT INTO admission_uplink_receipts (tenant_id,identity_id,exchange_key,operation,accepted_at,kind,first_accepted_at,receipt_id,payload_bytes)
SELECT tenant_id,identity_id,exchange_key,operation,COALESCE($5::bigint,accepted_at),'effect_completed',$6::bigint,receipt_id,$7::bigint FROM old`, tenant, identity, exchange, at.Add(-admission.ReceiptDedupWindow).UnixNano(), accepted, first, payloadBytes)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n != 0, err
}
