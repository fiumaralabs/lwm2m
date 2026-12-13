package sqlite

import (
	"context"
	"time"
)

// PendingUplink returns the original acceptance timestamp within the exchange
// lifetime, durably recording it before the caller runs the notification effect.
func (s *Registrations) PendingUplink(ctx context.Context, tenant, endpoint, exchange string, at time.Time) (time.Time, error) {
	var ns int64
	err := s.db.QueryRowContext(ctx, `INSERT INTO notify_pending_receipts(tenant,endpoint,exchange,accepted_ns) VALUES(?,?,?,?)
		ON CONFLICT(tenant,endpoint,exchange) DO UPDATE SET accepted_ns =
		CASE WHEN notify_pending_receipts.accepted_ns <= excluded.accepted_ns - ? THEN excluded.accepted_ns ELSE notify_pending_receipts.accepted_ns END
		RETURNING accepted_ns`, tenant, endpoint, exchange, at.UnixNano(), int64(247*time.Second)).Scan(&ns)
	if err != nil {
		return time.Time{}, err
	}
	return time.Unix(0, ns), nil
}

// CompletePendingUplink removes only the matching accepted instance.
func (s *Registrations) CompletePendingUplink(ctx context.Context, tenant, endpoint, exchange string, accepted time.Time) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM notify_pending_receipts WHERE tenant=? AND endpoint=? AND exchange=? AND accepted_ns=?`, tenant, endpoint, exchange, accepted.UnixNano())
	return err
}
