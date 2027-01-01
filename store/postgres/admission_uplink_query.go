package postgres

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/fiumaralabs/lwm2m/admission"
)

const advanceUplinkFloor = `INSERT INTO admission_uplink_floors (tenant_id,floor) VALUES ($1,$2) ON CONFLICT (tenant_id) DO UPDATE SET floor=GREATEST(admission_uplink_floors.floor,excluded.floor) RETURNING floor`

// LatestUplinkReceiptTime returns the greatest retained receipt time across
// tenants, or the zero time for an empty store.
func (s *AdmissionStore) LatestUplinkReceiptTime(ctx context.Context) (time.Time, error) {
	var nanos sql.NullInt64
	if err := s.db.QueryRowContext(ctx, `SELECT MAX(accepted_at) FROM admission_uplink_receipts`).Scan(&nanos); err != nil || !nanos.Valid {
		return time.Time{}, err
	}
	return time.Unix(0, nanos.Int64).UTC(), nil
}

// UplinkStreamEpoch identifies the lifetime of the receipt store.
func (s *AdmissionStore) UplinkStreamEpoch(ctx context.Context) (string, error) {
	var epoch string
	err := s.db.QueryRowContext(ctx, `SELECT epoch FROM admission_uplink_stream WHERE id=1`).Scan(&epoch)
	return epoch, err
}

// SetUplinkRetentionFloor advances the tenant's inclusive discarded-sequence
// boundary without pruning receipts.
func (s *AdmissionStore) SetUplinkRetentionFloor(ctx context.Context, tenant string, floor int64) error {
	if tenant == "" || floor < 0 {
		return errors.New("admission: invalid receipt floor")
	}
	_, err := execReadCommitted(ctx, s.db, advanceUplinkFloor, tenant, floor)
	return err
}

// PruneUplinkReceipts deletes tenant receipts below before and atomically
// advances the floor to before-1, clamped to the highest allocated ID so future
// receipts remain visible. Callers must preserve receipts needed for exchange
// deduplication (at least the exchange lifetime).
func (s *AdmissionStore) PruneUplinkReceipts(ctx context.Context, tenant string, before int64) (deleted int64, floor int64, err error) {
	if tenant == "" || before < 0 {
		return 0, 0, errors.New("admission: invalid receipt floor")
	}
	tx, err := beginReadCommitted(ctx, s.db)
	if err != nil {
		return 0, 0, err
	}
	defer tx.Rollback()
	// An uncommitted receipt already owns an allocated ID; wait for it.
	if err = lockUplinkStream(ctx, tx); err != nil {
		return 0, 0, err
	}
	deleted, err = deleteInBatches(ctx, tx, `DELETE FROM admission_uplink_receipts WHERE ctid = ANY(ARRAY(SELECT ctid FROM admission_uplink_receipts WHERE tenant_id=$1 AND id<$2 LIMIT $3))`, tenant, before)
	if err != nil {
		return 0, 0, err
	}
	var allocated int64
	if err = tx.QueryRowContext(ctx, `SELECT CASE WHEN is_called THEN last_value ELSE 0 END FROM admission_uplink_receipts_id_seq`).Scan(&allocated); err != nil {
		return 0, 0, err
	}
	if err = tx.QueryRowContext(ctx, advanceUplinkFloor, tenant, min(max(before-1, 0), allocated)).Scan(&floor); err != nil {
		return 0, 0, err
	}
	if err = tx.Commit(); err != nil {
		return 0, 0, err
	}
	return deleted, floor, nil
}

// UplinkRetentionFloor returns the tenant's retained cursor boundary.
func (s *AdmissionStore) UplinkRetentionFloor(ctx context.Context, tenant string) (int64, error) {
	var floor int64
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE((SELECT floor FROM admission_uplink_floors WHERE tenant_id=$1),0)`, tenant).Scan(&floor)
	return floor, err
}

// UplinkCursorKnown reports whether a sequence identifies a receipt in this tenant.
func (s *AdmissionStore) UplinkCursorKnown(ctx context.Context, tenant string, after int64) (bool, error) {
	var found bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM admission_uplink_receipts WHERE tenant_id=$1 AND id=$2)`, tenant, after).Scan(&found)
	return found, err
}

// UplinkUpgradeCursorKnown reports an old sequence moved by a receipt upgrade.
func (s *AdmissionStore) UplinkUpgradeCursorKnown(ctx context.Context, tenant string, after int64) (bool, error) {
	var found bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM admission_receipt_upgrade_cursors WHERE tenant_id=$1 AND id=$2)`, tenant, after).Scan(&found)
	return found, err
}

// ListUplinkReceipts reads a bounded tenant-specific page after a store sequence.
func (s *AdmissionStore) ListUplinkReceipts(ctx context.Context, tenant string, after int64, limit int) ([]admission.UplinkReceipt, error) {
	if tenant == "" || after < 0 || limit < 1 || limit > 1000 {
		return nil, errors.New("admission: invalid receipt query")
	}
	rows, err := s.db.QueryContext(ctx, `SELECT r.id,r.receipt_id,r.identity_id,s.endpoint,r.operation,r.accepted_at,r.kind,r.payload_bytes FROM admission_uplink_receipts r LEFT JOIN admission_stable_identities s ON s.tenant_id=r.tenant_id AND s.identity_id=r.identity_id WHERE r.tenant_id=$1 AND r.id>$2 ORDER BY r.id LIMIT $3`, tenant, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]admission.UplinkReceipt, 0)
	for rows.Next() {
		var r admission.UplinkReceipt
		var nanos int64
		if err := rows.Scan(&r.ID, &r.ReceiptID, &r.IdentityID, &r.Endpoint, &r.Operation, &nanos, &r.Kind, &r.PayloadBytes); err != nil {
			return nil, err
		}
		r.AcceptedAt = time.Unix(0, nanos).UTC()
		result = append(result, r)
	}
	return result, rows.Err()
}
