package admission

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// LatestUplinkReceiptTime returns the greatest retained receipt time across tenants.
// An empty store returns the zero time. Pruned receipts are not included.
func (s *SQLiteBindingStore) LatestUplinkReceiptTime(ctx context.Context) (time.Time, error) {
	var nanos sql.NullInt64
	if err := s.db.QueryRowContext(ctx, `SELECT MAX(accepted_at) FROM admission_uplink_receipts`).Scan(&nanos); err != nil {
		return time.Time{}, err
	}
	if !nanos.Valid {
		return time.Time{}, nil
	}
	return time.Unix(0, nanos.Int64).UTC(), nil
}

// UplinkReceipt is an acceptance record in insertion order. ID is a store-local sequence.
type UplinkReceipt struct {
	ID           int64     `json:"-"`
	ReceiptID    string    `json:"id"`
	IdentityID   string    `json:"identity_id"`
	Endpoint     *string   `json:"endpoint"`
	Operation    string    `json:"operation"`
	AcceptedAt   time.Time `json:"accepted_at"`
	Kind         string    `json:"kind"`
	PayloadBytes int64     `json:"payload_bytes"`
}

// UplinkStreamEpoch identifies the lifetime of the receipt store.
func (s *SQLiteBindingStore) UplinkStreamEpoch(ctx context.Context) (string, error) {
	var epoch string
	err := s.db.QueryRowContext(ctx, `SELECT epoch FROM admission_uplink_stream WHERE id=1`).Scan(&epoch)
	return epoch, err
}

// SetUplinkRetentionFloor advances the tenant's inclusive discarded-sequence boundary.
// This does not prune receipts; use PruneUplinkReceipts to do both atomically.
func (s *SQLiteBindingStore) SetUplinkRetentionFloor(ctx context.Context, tenant string, floor int64) error {
	if tenant == "" || floor < 0 {
		return errors.New("admission: invalid receipt floor")
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO admission_uplink_floors(tenant_id,floor) VALUES(?,?) ON CONFLICT(tenant_id) DO UPDATE SET floor=MAX(floor,excluded.floor)`, tenant, floor)
	return err
}

// PruneUplinkReceipts deletes tenant receipts below before and atomically advances
// the inclusive discarded-sequence floor. The proposed floor is before-1,
// clamped to [0, highest allocated ID] so future receipts remain visible.
// A previously higher floor is preserved. Callers must preserve receipts
// needed for exchange deduplication (at least the exchange lifetime).
func (s *SQLiteBindingStore) PruneUplinkReceipts(ctx context.Context, tenant string, before int64) (deleted int64, floor int64, err error) {
	if tenant == "" || before < 0 {
		return 0, 0, errors.New("admission: invalid receipt floor")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `DELETE FROM admission_uplink_receipts WHERE tenant_id=? AND id<?`, tenant, before)
	if err != nil {
		return 0, 0, err
	}
	deleted, err = result.RowsAffected()
	if err != nil {
		return 0, 0, err
	}
	boundary := int64(0)
	if before > 0 {
		boundary = before - 1
	}
	var allocated int64
	if err = tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT seq FROM sqlite_sequence WHERE name='admission_uplink_receipts'),0)`).Scan(&allocated); err != nil {
		return 0, 0, err
	}
	if boundary > allocated {
		boundary = allocated
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO admission_uplink_floors(tenant_id,floor) VALUES(?,?) ON CONFLICT(tenant_id) DO UPDATE SET floor=MAX(floor,excluded.floor)`, tenant, boundary); err != nil {
		return 0, 0, err
	}
	if err = tx.QueryRowContext(ctx, `SELECT floor FROM admission_uplink_floors WHERE tenant_id=?`, tenant).Scan(&floor); err != nil {
		return 0, 0, err
	}
	if err = tx.Commit(); err != nil {
		return 0, 0, err
	}
	return deleted, floor, nil
}

// UplinkRetentionFloor returns the tenant's retained cursor boundary.
func (s *SQLiteBindingStore) UplinkRetentionFloor(ctx context.Context, tenant string) (int64, error) {
	var floor int64
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE((SELECT floor FROM admission_uplink_floors WHERE tenant_id=?),0)`, tenant).Scan(&floor)
	return floor, err
}

// UplinkCursorKnown reports whether a sequence identifies a receipt in this tenant.
func (s *SQLiteBindingStore) UplinkCursorKnown(ctx context.Context, tenant string, after int64) (bool, error) {
	var found bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM admission_uplink_receipts WHERE tenant_id=? AND id=?)`, tenant, after).Scan(&found)
	return found, err
}

// ListUplinkReceipts reads a bounded tenant-specific page after a store sequence.
func (s *SQLiteBindingStore) ListUplinkReceipts(ctx context.Context, tenant string, after int64, limit int) ([]UplinkReceipt, error) {
	if tenant == "" || after < 0 || limit < 1 || limit > 1000 {
		return nil, errors.New("admission: invalid receipt query")
	}
	rows, err := s.db.QueryContext(ctx, `SELECT r.id,r.receipt_id,r.identity_id,s.endpoint,r.operation,r.accepted_at,r.kind,r.payload_bytes FROM admission_uplink_receipts r LEFT JOIN admission_stable_identities s ON s.tenant_id=r.tenant_id AND s.identity_id=r.identity_id WHERE r.tenant_id=? AND r.id>? ORDER BY r.id LIMIT ?`, tenant, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]UplinkReceipt, 0)
	for rows.Next() {
		var receipt UplinkReceipt
		var nanos int64
		if err := rows.Scan(&receipt.ID, &receipt.ReceiptID, &receipt.IdentityID, &receipt.Endpoint, &receipt.Operation, &nanos, &receipt.Kind, &receipt.PayloadBytes); err != nil {
			return nil, err
		}
		receipt.AcceptedAt = time.Unix(0, nanos).UTC()
		result = append(result, receipt)
	}
	return result, rows.Err()
}
