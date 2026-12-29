package postgres

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/fiumaralabs/lwm2m/admission"
)

var (
	_ admission.BindingStore        = (*AdmissionStore)(nil)
	_ admission.PendingBindingStore = (*AdmissionStore)(nil)
)

// samePendingRequest mirrors admission.samePending: the stored body must match
// its digest, and only the observation time may differ in a retry.
func samePendingRequest(old, body []byte, oldDigest string) bool {
	if fmt.Sprintf("%x", sha256.Sum256(old)) != oldDigest {
		return false
	}
	var previous, next map[string]json.RawMessage
	if json.Unmarshal(old, &previous) != nil || json.Unmarshal(body, &next) != nil || len(previous) != len(next) {
		return false
	}
	for key, value := range previous {
		if key != "observed_at" && !bytes.Equal(value, next[key]) {
			return false
		}
	}
	return true
}

// lockExchange serializes SavePending and CommitAdmitted for one exchange until
// tx ends. A row lock cannot do this: the pending row may not exist yet. It must
// be the first statement, so that later reads see what the previous holder did.
func lockExchange(ctx context.Context, tx *sql.Tx, id string) error {
	_, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "admission-exchange:"+id)
	return err
}

// SavePending atomically inserts the request or returns the original matching
// one. A conflicting request or an already bound exchange is rejected.
func (s *AdmissionStore) SavePending(ctx context.Context, id string, body []byte, digest string) ([]byte, error) {
	tx, err := beginReadCommitted(ctx, s.db)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err = lockExchange(ctx, tx, id); err != nil {
		return nil, err
	}
	var bound bool
	if err = tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM admission_exchange_bindings WHERE exchange_id=$1)`, id).Scan(&bound); err != nil {
		return nil, err
	}
	if bound {
		return nil, admission.ErrBindingConflict
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO admission_pending_exchanges (exchange_id,request_body,request_digest) VALUES ($1,$2,$3) ON CONFLICT(exchange_id) DO NOTHING`, id, body, digest); err != nil {
		return nil, err
	}
	var old []byte
	var oldDigest string
	if err = tx.QueryRowContext(ctx, `SELECT request_body,request_digest FROM admission_pending_exchanges WHERE exchange_id=$1`, id).Scan(&old, &oldDigest); err != nil {
		return nil, err
	}
	if !samePendingRequest(old, body, oldDigest) {
		return nil, admission.ErrBindingConflict
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return old, nil
}

// LookupExchange returns a pending exchange or a current accepted receipt.
// Absence and expired receipts are unknown, never terminal rejection.
func (s *AdmissionStore) LookupExchange(ctx context.Context, id string) (admission.ExchangeStatus, admission.Receipt, error) {
	var r admission.Receipt
	var issued, expires string
	var accepted, pending bool
	// One statement sees the receipt, binding and pending rows in one snapshot.
	err := s.db.QueryRowContext(ctx, `SELECT r.exchange_id IS NOT NULL,
		COALESCE(r.kind,''), COALESCE(r.reservation_id,''), COALESCE(r.decision_id,''),
		COALESCE(r.decision_digest,''), COALESCE(r.issued_at,''), COALESCE(r.expires_at,''),
		EXISTS (SELECT 1 FROM admission_pending_exchanges WHERE exchange_id=$1)
			AND NOT EXISTS (SELECT 1 FROM admission_exchange_bindings WHERE exchange_id=$1)
		FROM (SELECT 1) AS one LEFT JOIN admission_receipts r ON r.exchange_id=$1`, id).
		Scan(&accepted, &r.Kind, &r.ReservationID, &r.DecisionID, &r.DecisionDigest, &issued, &expires, &pending)
	if err != nil {
		return "", admission.Receipt{}, err
	}
	if !accepted {
		if pending {
			return admission.ExchangePending, admission.Receipt{}, nil
		}
		return "", admission.Receipt{}, admission.ErrExchangeUnknown
	}
	if r.Kind == "existing_admission" && issued == "" && expires == "" {
		return admission.ExchangeAccepted, r, nil
	}
	if r.IssuedAt, err = time.Parse(time.RFC3339Nano, issued); err != nil {
		return "", admission.Receipt{}, err
	}
	if r.ExpiresAt, err = time.Parse(time.RFC3339Nano, expires); err != nil {
		return "", admission.Receipt{}, err
	}
	if !r.ExpiresAt.After(admission.ReceiptClock(ctx)()) {
		return "", admission.Receipt{}, admission.ErrExchangeUnknown
	}
	return admission.ExchangeAccepted, r, nil
}

// BindAndMarkApplied records first use of an exchange without a receipt. An
// identical repeat reports true. Endpoint is not stored, so it is not compared.
func (s *AdmissionStore) BindAndMarkApplied(ctx context.Context, b admission.Binding) (bool, error) {
	tx, err := beginReadCommitted(ctx, s.db)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `INSERT INTO admission_exchange_bindings (exchange_id,tenant_id,identity_id,fingerprint,request_digest,decision_digest,applied) VALUES ($1,$2,$3,$4,$5,$6,1) ON CONFLICT(exchange_id) DO NOTHING`, b.ExchangeID, b.TenantID, b.IdentityID, b.Fingerprint, b.RequestDigest, b.DecisionDigest)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	if n == 0 {
		old := admission.Binding{ExchangeID: b.ExchangeID, Endpoint: b.Endpoint}
		if err = tx.QueryRowContext(ctx, `SELECT tenant_id,identity_id,fingerprint,request_digest,decision_digest FROM admission_exchange_bindings WHERE exchange_id=$1`, b.ExchangeID).Scan(&old.TenantID, &old.IdentityID, &old.Fingerprint, &old.RequestDigest, &old.DecisionDigest); err != nil {
			return false, err
		}
		if old != b {
			return false, admission.ErrBindingConflict
		}
	}
	if err = tx.Commit(); err != nil {
		return false, err
	}
	return n == 0, nil
}

// Prune removes receipts and binding payloads once DefaultBindingRetention has
// passed after expiry. A minimal tombstone per exchange is kept forever as the
// replay barrier. Bindings without an expiry and pending requests are retained.
func (s *AdmissionStore) Prune(ctx context.Context, now time.Time) error {
	tx, err := beginReadCommitted(ctx, s.db)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Expiries are compared in Go because timestamptz drops nanoseconds. The
	// fixed order keeps concurrent prunes from deadlocking on row locks.
	rows, err := tx.QueryContext(ctx, `SELECT exchange_id,expires_at FROM admission_exchange_bindings WHERE expires_at IS NOT NULL ORDER BY exchange_id`)
	if err != nil {
		return err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id, raw string
		if err = rows.Scan(&id, &raw); err != nil {
			return err
		}
		expiry, err := time.Parse(time.RFC3339Nano, raw)
		if err != nil {
			return err
		}
		if now.After(expiry.Add(admission.DefaultBindingRetention)) {
			ids = append(ids, id)
		}
	}
	if err = rows.Err(); err != nil {
		return err
	}
	for _, id := range ids {
		if _, err = tx.ExecContext(ctx, `DELETE FROM admission_receipts WHERE exchange_id=$1`, id); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE admission_exchange_bindings SET tenant_id='',identity_id='',fingerprint='',request_digest='',expires_at=NULL WHERE exchange_id=$1`, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}
