package admission

import (
	"context"
	"errors"
	"time"
)

// HasUplink reports a previously completed exchange within its lifetime.
func (s *SQLiteBindingStore) HasUplink(ctx context.Context, tenant, identity, exchange string, at time.Time) (bool, error) {
	if exchange == "" {
		return false, nil
	}
	var count int
	err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM admission_uplink_receipts WHERE tenant_id=? AND identity_id=? AND exchange_key=? AND accepted_at>? AND kind='effect_completed'`, tenant, identity, exchange, at.Add(-247*time.Second).UnixNano()).Scan(&count)
	return count != 0, err
}

// RecordUplink commits generic acceptance evidence. The exchange key is scoped
// to the authenticated peer and MID, never a payload or credential. Empty keys
// denote bindings without MIDs and are intentionally not deduplicated.
func (s *SQLiteBindingStore) RecordUplink(ctx context.Context, tenant, identity, exchange, operation string, at time.Time) (bool, error) {
	return s.recordUplink(ctx, tenant, identity, exchange, operation, at, "existing_admission")
}

// RecordCompletedUplink records an effect that has already run. Older rows do
// not prove completion and must not suppress a retransmission.
func (s *SQLiteBindingStore) RecordCompletedUplink(ctx context.Context, tenant, identity, exchange, operation string, at time.Time) (bool, error) {
	return s.recordUplink(ctx, tenant, identity, exchange, operation, at, "effect_completed")
}

func (s *SQLiteBindingStore) recordUplink(ctx context.Context, tenant, identity, exchange, operation string, at time.Time, kind string) (bool, error) {
	if tenant == "" || identity == "" || (operation != "send" && operation != "notify") {
		return false, errors.New("admission: invalid uplink receipt")
	}
	for !s.mu.TryLock() {
		timer := time.NewTimer(5 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return false, ctx.Err()
		case <-timer.C:
		}
	}
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return false, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	// Acquire the write reservation before reading, so another SQLite writer
	// cannot invalidate a deferred read transaction during its upgrade.
	if _, err = tx.ExecContext(ctx, `UPDATE admission_uplink_receipts SET kind=kind WHERE 0`); err != nil {
		return false, err
	}
	var admitted int
	if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM admission_stable_identities WHERE tenant_id=? AND identity_id=?`, tenant, identity).Scan(&admitted); err != nil {
		return false, err
	}
	if admitted == 0 {
		return false, errors.New("admission: identity not admitted")
	}
	if exchange != "" {
		var count int
		err = tx.QueryRowContext(ctx, `SELECT count(*) FROM admission_uplink_receipts WHERE tenant_id=? AND identity_id=? AND exchange_key=? AND accepted_at>? AND kind=?`, tenant, identity, exchange, at.Add(-247*time.Second).UnixNano(), kind).Scan(&count)
		if err != nil {
			return false, err
		}
		if count != 0 {
			return false, nil
		}
		if kind == "effect_completed" {
			result, err := tx.ExecContext(ctx, `UPDATE admission_uplink_receipts SET kind='effect_completed' WHERE id=(SELECT id FROM admission_uplink_receipts WHERE tenant_id=? AND identity_id=? AND exchange_key=? AND accepted_at>? AND kind='existing_admission' ORDER BY accepted_at DESC, id DESC LIMIT 1)`, tenant, identity, exchange, at.Add(-247*time.Second).UnixNano())
			if err != nil {
				return false, err
			}
			updated, err := result.RowsAffected()
			if err != nil {
				return false, err
			}
			if updated != 0 {
				return true, tx.Commit()
			}
		}
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO admission_uplink_receipts (tenant_id,identity_id,exchange_key,operation,accepted_at,kind) VALUES (?,?,?,?,?,?)`, tenant, identity, exchange, operation, at.UnixNano(), kind)
	if err != nil {
		return false, err
	}
	return true, tx.Commit()
}
