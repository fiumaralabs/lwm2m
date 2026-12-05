package admission

import (
	"context"
	"errors"
	"time"
)

// UplinkReceipt is an acceptance record in insertion order. ID is a store-local sequence.
type UplinkReceipt struct {
	ID         int64     `json:"-"`
	IdentityID string    `json:"identity_id"`
	Endpoint   *string   `json:"endpoint"`
	Operation  string    `json:"operation"`
	AcceptedAt time.Time `json:"accepted_at"`
	Kind       string    `json:"kind"`
}

// UplinkStreamEpoch identifies the lifetime of the receipt store.
func (s *SQLiteBindingStore) UplinkStreamEpoch(ctx context.Context) (string, error) {
	var epoch string
	err := s.db.QueryRowContext(ctx, `SELECT epoch FROM admission_uplink_stream WHERE id=1`).Scan(&epoch)
	return epoch, err
}

// SetUplinkRetentionFloor advances the tenant's inclusive discarded-sequence boundary.
// This does not prune receipts; a future pruning operation must update it atomically.
func (s *SQLiteBindingStore) SetUplinkRetentionFloor(ctx context.Context, tenant string, floor int64) error {
	if tenant == "" || floor < 0 {
		return errors.New("admission: invalid receipt floor")
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO admission_uplink_floors(tenant_id,floor) VALUES(?,?) ON CONFLICT(tenant_id) DO UPDATE SET floor=MAX(floor,excluded.floor)`, tenant, floor)
	return err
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
	rows, err := s.db.QueryContext(ctx, `SELECT r.id,r.identity_id,s.endpoint,r.operation,r.accepted_at,r.kind FROM admission_uplink_receipts r LEFT JOIN admission_stable_identities s ON s.tenant_id=r.tenant_id AND s.identity_id=r.identity_id WHERE r.tenant_id=? AND r.id>? ORDER BY r.id LIMIT ?`, tenant, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]UplinkReceipt, 0)
	for rows.Next() {
		var receipt UplinkReceipt
		var nanos int64
		if err := rows.Scan(&receipt.ID, &receipt.IdentityID, &receipt.Endpoint, &receipt.Operation, &nanos, &receipt.Kind); err != nil {
			return nil, err
		}
		receipt.AcceptedAt = time.Unix(0, nanos).UTC()
		result = append(result, receipt)
	}
	return result, rows.Err()
}
