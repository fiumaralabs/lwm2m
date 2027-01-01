package postgres

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"time"

	"github.com/fiumaralabs/lwm2m/admission"
)

// AdmissionStore uses a shared PostgreSQL pool; the owning DB controls its lifetime.
type AdmissionStore struct {
	db     *pool
	uplink admissionUplinkState
}

// NewAdmissionStore creates an admission store backed by db's pool.
func NewAdmissionStore(db *DB) *AdmissionStore { return &AdmissionStore{db: db.db} }

// beginReadCommitted starts an admission transaction. The admission locks order
// writers only if each statement sees what the previous lock holder committed,
// so the level must not depend on the server's or session's default.
func beginReadCommitted(ctx context.Context, db *pool) (*poolTx, error) {
	return db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
}

// execReadCommitted runs one statement in its own READ COMMITTED transaction.
func execReadCommitted(ctx context.Context, db *pool, query string, args ...any) (sql.Result, error) {
	tx, err := beginReadCommitted(ctx, db)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	return result, tx.Commit()
}

// Close leaves the borrowed pool open.
func (s *AdmissionStore) Close() error { return nil }

func (s *AdmissionStore) IsAdmitted(ctx context.Context, tenant, identity, fingerprint string) (bool, error) {
	var found bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM admission_stable_identities WHERE tenant_id=$1 AND identity_id=$2)`, tenant, identity).Scan(&found)
	return found, err
}

func (s *AdmissionStore) AdmittedIdentities(ctx context.Context, tenant string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT identity_id FROM admission_stable_identities WHERE tenant_id=$1`, tenant)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (s *AdmissionStore) GrandfatherIdentities(ctx context.Context, tenant string, identities []string) error {
	tx, err := beginReadCommitted(ctx, s.db)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Lock rows in one order so concurrent calls cannot deadlock.
	for _, id := range slices.Sorted(slices.Values(identities)) {
		if _, err = tx.ExecContext(ctx, `INSERT INTO admission_stable_identities (tenant_id,identity_id) VALUES ($1,$2) ON CONFLICT DO NOTHING`, tenant, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *AdmissionStore) CommitRestored(ctx context.Context, effect func(*sql.Tx) error) error {
	if effect == nil {
		return errors.New("admission: nil effect")
	}
	tx, err := beginReadCommitted(ctx, s.db)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = effect(tx.Tx); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *AdmissionStore) CommitAdmitted(ctx context.Context, b admission.Binding, r admission.Receipt, effect func(*sql.Tx) error) error {
	now := admission.ReceiptClock(ctx)
	check := func() error {
		if !r.ExpiresAt.After(now()) {
			return &admission.ReceiptExpiredError{ExpiresAt: r.ExpiresAt}
		}
		return nil
	}
	if err := check(); err != nil {
		return err
	}
	if r.DecisionDigest != b.DecisionDigest {
		return admission.ErrBindingConflict
	}
	if effect == nil {
		return errors.New("admission: nil effect")
	}
	tx, err := beginReadCommitted(ctx, s.db)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = lockExchange(ctx, tx, b.ExchangeID); err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO admission_exchange_bindings (exchange_id,tenant_id,identity_id,fingerprint,request_digest,decision_digest,applied,expires_at,first_seen) VALUES ($1,$2,$3,$4,$5,$6,1,$7,$8) ON CONFLICT(exchange_id) DO NOTHING`, b.ExchangeID, b.TenantID, b.IdentityID, b.Fingerprint, b.RequestDigest, b.DecisionDigest, r.ExpiresAt.UTC().Format(time.RFC3339Nano), now().UnixNano())
	if err != nil {
		return err
	}
	var pending string
	err = tx.QueryRowContext(ctx, `SELECT request_digest FROM admission_pending_exchanges WHERE exchange_id=$1 FOR UPDATE`, b.ExchangeID).Scan(&pending)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err == nil && pending != b.RequestDigest {
		return admission.ErrBindingConflict
	}
	if err = check(); err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		var old admission.Binding
		var decisionID, reservationID, digest, issued, expires, kind string
		old.ExchangeID = b.ExchangeID
		old.Endpoint = b.Endpoint
		err = tx.QueryRowContext(ctx, `SELECT b.tenant_id,b.identity_id,b.fingerprint,b.request_digest,b.decision_digest,r.decision_id,r.reservation_id,r.decision_digest,r.issued_at,r.expires_at,r.kind FROM admission_exchange_bindings b JOIN admission_receipts r ON r.exchange_id=b.exchange_id WHERE b.exchange_id=$1`, b.ExchangeID).Scan(&old.TenantID, &old.IdentityID, &old.Fingerprint, &old.RequestDigest, &old.DecisionDigest, &decisionID, &reservationID, &digest, &issued, &expires, &kind)
		if errors.Is(err, sql.ErrNoRows) {
			return admission.ErrBindingConflict
		}
		if err != nil {
			return err
		}
		if old != b || kind != "admitted" || decisionID != r.DecisionID || reservationID != r.ReservationID || digest != r.DecisionDigest || issued != r.IssuedAt.UTC().Format(time.RFC3339Nano) || expires != r.ExpiresAt.UTC().Format(time.RFC3339Nano) {
			return admission.ErrBindingConflict
		}
		return tx.Commit()
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO admission_receipts (exchange_id,decision_id,decision_digest,issued_at,expires_at,committed_at,reservation_id) VALUES ($1,$2,$3,$4,$5,$6,$7)`, b.ExchangeID, r.DecisionID, r.DecisionDigest, r.IssuedAt.UTC().Format(time.RFC3339Nano), r.ExpiresAt.UTC().Format(time.RFC3339Nano), time.Now().UnixNano(), r.ReservationID)
	if err != nil {
		return err
	}
	if err = check(); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO admission_identities (tenant_id,identity_id,fingerprint) VALUES ($1,$2,$3) ON CONFLICT DO NOTHING`, b.TenantID, b.IdentityID, b.Fingerprint); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO admission_stable_identities (tenant_id,identity_id,endpoint) VALUES ($1,$2,NULLIF($3,'')) ON CONFLICT DO NOTHING`, b.TenantID, b.IdentityID, b.Endpoint); err != nil {
		return err
	}
	if err = effect(tx.Tx); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM admission_pending_exchanges WHERE exchange_id=$1`, b.ExchangeID); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *AdmissionStore) CommitExisting(ctx context.Context, exchangeID, tenant, identity, fingerprint, requestDigest string, effect func(*sql.Tx) error) error {
	if requestDigest == "" {
		return errors.New("admission: empty request digest")
	}
	if effect == nil {
		return errors.New("admission: nil effect")
	}
	tx, err := beginReadCommitted(ctx, s.db)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `INSERT INTO admission_exchange_bindings (exchange_id,tenant_id,identity_id,fingerprint,request_digest,decision_digest,applied) SELECT $1,$2,$3,$4,$5,'',1 WHERE EXISTS (SELECT 1 FROM admission_stable_identities WHERE tenant_id=$2 AND identity_id=$3) ON CONFLICT(exchange_id) DO NOTHING`, exchangeID, tenant, identity, fingerprint, requestDigest)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		var admitted bool
		if err = tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM admission_stable_identities WHERE tenant_id=$1 AND identity_id=$2)`, tenant, identity).Scan(&admitted); err != nil {
			return err
		}
		if !admitted {
			return admission.ErrNotAdmitted
		}
		var t, i, f, d, kind string
		err = tx.QueryRowContext(ctx, `SELECT b.tenant_id,b.identity_id,b.fingerprint,b.request_digest,r.kind FROM admission_exchange_bindings b JOIN admission_receipts r ON r.exchange_id=b.exchange_id WHERE b.exchange_id=$1`, exchangeID).Scan(&t, &i, &f, &d, &kind)
		if errors.Is(err, sql.ErrNoRows) {
			return admission.ErrBindingConflict
		}
		if err != nil {
			return err
		}
		if t != tenant || i != identity || f != fingerprint || d != requestDigest || kind != "existing_admission" {
			return admission.ErrBindingConflict
		}
		return tx.Commit()
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO admission_receipts (exchange_id,decision_id,decision_digest,issued_at,expires_at,committed_at,kind,reservation_id) VALUES ($1,'','','','',$2,'existing_admission','')`, exchangeID, time.Now().UnixNano()); err != nil {
		return err
	}
	if err = effect(tx.Tx); err != nil {
		return err
	}
	return tx.Commit()
}
