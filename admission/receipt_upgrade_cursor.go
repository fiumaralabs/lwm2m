package admission

import "context"

// UplinkUpgradeCursorKnown reports an old sequence moved by a receipt upgrade.
func (s *SQLiteBindingStore) UplinkUpgradeCursorKnown(ctx context.Context, tenant string, after int64) (bool, error) {
	var exists bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='admission_receipt_upgrade_cursors')`).Scan(&exists); err != nil || !exists {
		return false, err
	}
	var known bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM admission_receipt_upgrade_cursors WHERE tenant_id=? AND id=?)`, tenant, after).Scan(&known)
	return known, err
}
