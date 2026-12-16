package admission

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/fiumaralabs/lwm2m/internal/receipttesthook"
)

// ReceiptDedupWindow bounds how long a retransmission may upgrade a receipt.
const ReceiptDedupWindow = 247 * time.Second

type gapSnapshot struct {
	gaps map[string]ReceiptGap
}

// addPendingGaps publishes immutable snapshots without waiting for SQLite.
func (s *SQLiteBindingStore) addPendingGaps(in map[string]ReceiptGap) {
	for {
		old := s.pendingGaps.Load()
		next := &gapSnapshot{gaps: make(map[string]ReceiptGap)}
		if old != nil {
			for tenant, gap := range old.gaps {
				next.gaps[tenant] = gap
			}
		}
		for tenant, gap := range in {
			if prior, ok := next.gaps[tenant]; ok {
				if prior.From.Before(gap.From) {
					gap.From = prior.From
				}
				if prior.To.After(gap.To) {
					gap.To = prior.To
				}
			}
			next.gaps[tenant] = gap
		}
		if s.pendingGaps.CompareAndSwap(old, next) {
			return
		}
	}
}

// HasUplink reports a previously completed exchange within its lifetime.
func (s *SQLiteBindingStore) HasUplink(ctx context.Context, tenant, identity, exchange string, at time.Time) (bool, error) {
	if exchange == "" {
		return false, nil
	}
	var count int
	err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM admission_uplink_receipts WHERE tenant_id=? AND identity_id=? AND exchange_key=? AND COALESCE(first_accepted_at,accepted_at)>? AND kind='effect_completed'`, tenant, identity, exchange, at.Add(-ReceiptDedupWindow).UnixNano()).Scan(&count)
	return count != 0, err
}

// RecordUplink commits generic acceptance evidence. The exchange key is scoped
// to the authenticated peer and MID, never a payload or credential. Empty keys
// denote bindings without MIDs and are intentionally not deduplicated.
func (s *SQLiteBindingStore) RecordUplink(ctx context.Context, tenant, identity, exchange, operation string, at time.Time) (bool, error) {
	return s.recordUplink(ctx, tenant, identity, exchange, operation, at, at, "existing_admission", false, 0)
}

// RecordCompletedUplink records an effect that has already run. Older rows do
// not prove completion and must not suppress a retransmission.
func (s *SQLiteBindingStore) RecordCompletedUplink(ctx context.Context, tenant, identity, exchange, operation string, at time.Time) (bool, error) {
	return s.recordUplink(ctx, tenant, identity, exchange, operation, at, at, "effect_completed", false, 0)
}

// RecordCompletedUplinkAtFirstAcceptance keeps dedup expiry independent of coverage time.
func (s *SQLiteBindingStore) RecordCompletedUplinkAtFirstAcceptance(ctx context.Context, tenant, identity, exchange, operation string, at, firstAccepted time.Time) (bool, error) {
	return s.recordUplink(ctx, tenant, identity, exchange, operation, at, firstAccepted, "effect_completed", true, 0)
}

// RecordCompletedUplinkBytes records the accepted application payload length.
// A zero firstAccepted uses the ordinary acceptance timestamp.
func (s *SQLiteBindingStore) RecordCompletedUplinkBytes(ctx context.Context, tenant, identity, exchange, operation string, at, firstAccepted time.Time, payloadBytes int) (bool, error) {
	separate := !firstAccepted.IsZero()
	if !separate {
		firstAccepted = at
	}
	return s.recordUplink(ctx, tenant, identity, exchange, operation, at, firstAccepted, "effect_completed", separate, payloadBytes)
}

func (s *SQLiteBindingStore) recordUplink(ctx context.Context, tenant, identity, exchange, operation string, at, firstAccepted time.Time, kind string, separateFirst bool, payloadBytes int) (fresh bool, resultErr error) {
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
	locked := false
	rejectedPreRun := false
	defer func() {
		if locked {
			defer s.mu.Unlock()
		}
		if resultErr != nil && !rejectedPreRun && validGapInterval(at, at) {
			s.addPendingGaps(map[string]ReceiptGap{tenant: {From: at, To: at, Reason: "receipt_write_failed"}})
		}
	}()
	for !s.mu.TryLock() {
		timer := time.NewTimer(5 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return false, ctx.Err()
		case <-timer.C:
		}
	}
	locked = true
	if err := ctx.Err(); err != nil {
		return false, err
	}
	// Recovery covers an open run from its durable start less the dedup
	// window. Older writes must first advance the run, before any effect.
	stage = "read run coverage"
	var start sql.NullInt64
	if err := s.db.QueryRowContext(ctx, `SELECT MIN(started_ns) FROM admission_receipt_runs WHERE closed=0`).Scan(&start); err != nil {
		return false, err
	}
	if start.Valid && at.Before(time.Unix(0, start.Int64).Add(-ReceiptDedupWindow)) {
		rejectedPreRun = true
		return false, errors.New("admission: receipt predates durable run coverage")
	}
	stage = "begin transaction"
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	// Acquire the write reservation before reading, so another SQLite writer
	// cannot invalidate a deferred read transaction during its upgrade.
	stage = "acquire write reservation"
	if _, err = tx.ExecContext(ctx, `UPDATE admission_uplink_receipts SET kind=kind WHERE 0`); err != nil {
		return false, err
	}
	stage = "check identity"
	var admitted int
	if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM admission_stable_identities WHERE tenant_id=? AND identity_id=?`, tenant, identity).Scan(&admitted); err != nil {
		return false, err
	}
	if admitted == 0 {
		return false, errors.New("admission: identity not admitted")
	}
	// Coordinate commits without delaying failure publication on SQLite I/O.
	for !s.gapMu.TryLock() {
		timer := time.NewTimer(5 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return false, ctx.Err()
		case <-timer.C:
		}
	}
	defer s.gapMu.Unlock()
	stage = "write receipt and commit"
	commit := func() error {
		if _, err := tx.ExecContext(ctx, `UPDATE admission_receipt_runs SET high_water_ns=MAX(high_water_ns,?) WHERE closed=0`, at.UnixNano()); err != nil {
			return err
		}
		writeGaps := func(ctx context.Context, tx *sql.Tx, snapshot *gapSnapshot) error {
			if snapshot != nil {
				for tenant, gap := range snapshot.gaps {
					if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO admission_receipt_gaps(tenant_id,from_ns,to_ns,reason) VALUES(?,?,?,?)`, tenant, gap.From.UnixNano(), gap.To.UnixNano(), gap.Reason); err != nil {
						return err
					}
					if _, err := tx.ExecContext(ctx, `UPDATE admission_receipt_runs SET high_water_ns=MAX(high_water_ns,?) WHERE closed=0`, gap.To.UnixNano()); err != nil {
						return err
					}
				}
			}
			return nil
		}
		snapshot := s.pendingGaps.Load()
		if err := writeGaps(ctx, tx, snapshot); err != nil {
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		if receipttesthook.AfterReceiptCommit != nil {
			receipttesthook.AfterReceiptCommit()
		}
		if snapshot != nil {
			s.pendingGaps.CompareAndSwap(snapshot, nil)
		}
		// A failure can publish while Commit waits for a reader. Persist it
		// before acknowledging the receipt; publication never waits on SQLite.
		flushCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		for {
			late := s.pendingGaps.Load()
			if late == nil {
				return nil
			}
			gapTx, err := s.db.BeginTx(flushCtx, nil)
			if err != nil {
				return err
			}
			if err = writeGaps(flushCtx, gapTx, late); err != nil {
				gapTx.Rollback()
				return err
			}
			if err = gapTx.Commit(); err != nil {
				return err
			}
			s.pendingGaps.CompareAndSwap(late, nil)
		}
	}
	if exchange != "" {
		var count int
		err = tx.QueryRowContext(ctx, `SELECT count(*) FROM admission_uplink_receipts WHERE tenant_id=? AND identity_id=? AND exchange_key=? AND COALESCE(first_accepted_at,accepted_at)>? AND kind=?`, tenant, identity, exchange, at.Add(-ReceiptDedupWindow).UnixNano(), kind).Scan(&count)
		if err != nil {
			return false, err
		}
		if count != 0 {
			return false, nil
		}
		if kind == "effect_completed" {
			// Preserve the old cursor while allocating a new feed position.
			if _, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS admission_receipt_upgrade_cursors (tenant_id TEXT NOT NULL, id INTEGER NOT NULL, PRIMARY KEY (tenant_id,id))`); err != nil {
				return false, err
			}
			result, err := tx.ExecContext(ctx, `INSERT INTO admission_uplink_receipts (tenant_id,identity_id,exchange_key,operation,accepted_at,kind,first_accepted_at,receipt_id,payload_bytes) SELECT tenant_id,identity_id,exchange_key,operation,CASE WHEN ? THEN ? ELSE accepted_at END,'effect_completed',CASE WHEN ? THEN ? ELSE NULL END,receipt_id,? FROM admission_uplink_receipts WHERE tenant_id=? AND identity_id=? AND exchange_key=? AND accepted_at>? AND kind='existing_admission' ORDER BY accepted_at DESC, id DESC LIMIT 1`, separateFirst, at.UnixNano(), separateFirst, firstAccepted.UnixNano(), payloadBytes, tenant, identity, exchange, at.Add(-ReceiptDedupWindow).UnixNano())
			if err != nil {
				return false, err
			}
			updated, err := result.RowsAffected()
			if err != nil {
				return false, err
			}
			if updated != 0 {
				args := []any{tenant, identity, exchange, at.Add(-ReceiptDedupWindow).UnixNano()}
				if _, err := tx.ExecContext(ctx, `INSERT INTO admission_receipt_upgrade_cursors (tenant_id,id) SELECT tenant_id,id FROM admission_uplink_receipts WHERE tenant_id=? AND identity_id=? AND exchange_key=? AND accepted_at>? AND kind='existing_admission' ORDER BY accepted_at DESC, id DESC LIMIT 1`, args...); err != nil {
					return false, err
				}
				if _, err := tx.ExecContext(ctx, `DELETE FROM admission_uplink_receipts WHERE id=(SELECT id FROM admission_uplink_receipts WHERE tenant_id=? AND identity_id=? AND exchange_key=? AND accepted_at>? AND kind='existing_admission' ORDER BY accepted_at DESC, id DESC LIMIT 1)`, args...); err != nil {
					return false, err
				}
				return true, commit()
			}
		}
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO admission_uplink_receipts (tenant_id,identity_id,exchange_key,operation,accepted_at,kind,first_accepted_at,receipt_id,payload_bytes) VALUES (?,?,?,?,?,?,?,lower(hex(randomblob(16))),?)`, tenant, identity, exchange, operation, at.UnixNano(), kind, firstAccepted.UnixNano(), payloadBytes)
	if err != nil {
		return false, err
	}
	return true, commit()
}
