package sqlite

import (
	"database/sql"
	"errors"
	"time"

	"github.com/fiumaralabs/lwm2m/security/oscore"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store"
	sqlite3 "modernc.org/sqlite"
	sqlite3lib "modernc.org/sqlite/lib"
)

// SetCredentialCommitBarrier configures commit fencing before use.
func (s *Devices) SetCredentialCommitBarrier(b store.CredentialCommitBarrier) {
	s.credentialCommitBarrier = b
}

// DeleteCredentialSet revokes both credentials in a single transaction.
func (s *Devices) DeleteCredentialSet(tenant, endpoint string) (bool, error) {
	if s.credentialCommitBarrier != nil {
		s.credentialCommitBarrier.Lock()
		defer s.credentialCommitBarrier.Unlock()
	}
	tx, err := s.db.Begin()
	if err != nil {
		return false, errOSCOREWrite
	}
	defer tx.Rollback()
	result, err := tx.Exec("UPDATE devices SET endpoint=endpoint WHERE tenant=? AND endpoint=?", tenant, endpoint)
	if err != nil {
		return false, errOSCOREWrite
	}
	n, err := result.RowsAffected()
	if err != nil {
		return false, errOSCOREWrite
	}
	if n == 0 {
		return false, store.ErrDeviceNotFound
	}
	var ambiguous bool
	if err = tx.QueryRow("SELECT EXISTS(SELECT 1 FROM devices WHERE endpoint=? AND tenant<>?)", endpoint, tenant).Scan(&ambiguous); err != nil {
		return false, errOSCOREWrite
	}
	if ambiguous {
		return false, errors.New("sqlite: ambiguous security credential owner")
	}
	r1, err := tx.Exec("DELETE FROM security WHERE endpoint=?", endpoint)
	if err != nil {
		return false, errOSCOREWrite
	}
	r2, err := tx.Exec("DELETE FROM oscore_credentials WHERE tenant=? AND endpoint=?", tenant, endpoint)
	if err != nil {
		return false, errOSCOREWrite
	}
	n1, e1 := r1.RowsAffected()
	n2, e2 := r2.RowsAffected()
	if e1 != nil || e2 != nil {
		return false, errOSCOREWrite
	}
	if err = tx.Commit(); err != nil {
		return false, errOSCOREWrite
	}
	return n1+n2 > 0, nil
}

// PutCredentialSet writes both credentials in one transaction. A missing device
// or either uniqueness conflict leaves the previous set unchanged.
func (s *Devices) PutCredentialSet(tenant, endpoint string, security server.SecurityInfo, params oscore.Params) (bool, error) {
	if s.credentialCommitBarrier != nil {
		s.credentialCommitBarrier.Lock()
		defer s.credentialCommitBarrier.Unlock()
	}
	if security.Endpoint != endpoint || len(security.PublicKey) != 0 {
		return false, errors.New("sqlite: invalid security credential")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return false, errOSCOREWrite
	}
	defer tx.Rollback()
	// Take the write lock before checking device existence to serialize deletion.
	if _, err = tx.Exec("UPDATE devices SET endpoint=endpoint WHERE tenant=? AND endpoint=?", tenant, endpoint); err != nil {
		return false, errOSCOREWrite
	}
	var exists int
	if err = tx.QueryRow("SELECT 1 FROM devices WHERE tenant=? AND endpoint=?", tenant, endpoint).Scan(&exists); errors.Is(err, sql.ErrNoRows) {
		return false, store.ErrDeviceNotFound
	} else if err != nil {
		return false, errOSCOREWrite
	}
	var ambiguous bool
	if err = tx.QueryRow("SELECT EXISTS(SELECT 1 FROM devices WHERE endpoint=? AND tenant<>?)", endpoint, tenant).Scan(&ambiguous); err != nil {
		return false, errOSCOREWrite
	}
	if ambiguous {
		return false, errors.New("sqlite: ambiguous security credential owner")
	}
	var previous int
	err = tx.QueryRow("SELECT 1 FROM security WHERE endpoint=?", endpoint).Scan(&previous)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, errOSCOREWrite
	}
	var written string
	err = tx.QueryRow(`INSERT INTO security(endpoint,psk_identity,psk_key,x509,updated_at) VALUES(?,?,?,?,?)
 ON CONFLICT(endpoint) DO UPDATE SET psk_identity=excluded.psk_identity,psk_key=excluded.psk_key,x509=excluded.x509,updated_at=excluded.updated_at
 ON CONFLICT DO NOTHING RETURNING endpoint`, endpoint, security.PSKIdentity, security.PSKKey, security.X509, time.Now().UTC().Format(time.RFC3339Nano)).Scan(&written)
	var sqliteErr *sqlite3.Error
	if errors.Is(err, sql.ErrNoRows) || errors.As(err, &sqliteErr) && sqliteErr.Code() == sqlite3lib.SQLITE_CONSTRAINT_UNIQUE {
		return false, server.ErrDuplicatePSKIdentity
	}
	if err != nil {
		return false, errOSCOREWrite
	}
	oscoreExisted, err := putOSCORETx(tx, tenant, endpoint, params)
	if err != nil {
		return false, err
	}
	if err = tx.Commit(); err != nil {
		return false, errOSCOREWrite
	}
	return previous != 0 || oscoreExisted, nil
}
