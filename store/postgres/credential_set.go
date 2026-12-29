package postgres

import (
	"bytes"
	"crypto/sha256"
	"crypto/sha512"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/fiumaralabs/lwm2m/security/oscore"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store"
	"github.com/jackc/pgx/v5/pgconn"
)

func lockCredentialDevice(tx *sql.Tx, tenant, endpoint string) error {
	// Prevent a concurrent device insert from making the endpoint ambiguous.
	if _, err := tx.Exec(`LOCK TABLE devices IN SHARE ROW EXCLUSIVE MODE`); err != nil {
		return errOSCOREWrite
	}
	var exists, ambiguous bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM devices WHERE tenant=$1 AND endpoint=$2), EXISTS(SELECT 1 FROM devices WHERE tenant<>$1 AND endpoint=$2)`, tenant, endpoint).Scan(&exists, &ambiguous); err != nil {
		return errOSCOREWrite
	}
	if !exists {
		return store.ErrDeviceNotFound
	}
	if ambiguous {
		return errors.New("postgres: ambiguous security credential owner")
	}
	return nil
}

// SetCredentialCommitBarrier configures commit fencing before use.
func (s *Devices) SetCredentialCommitBarrier(b store.CredentialCommitBarrier) {
	s.credentialCommitBarrier = b
}

func (s *Devices) PutCredentialSet(tenant, endpoint string, security server.SecurityInfo, p oscore.Params) (bool, error) {
	if s.credentialCommitBarrier != nil {
		s.credentialCommitBarrier.Lock()
		defer s.credentialCommitBarrier.Unlock()
	}
	if security.Endpoint != endpoint || len(security.PublicKey) != 0 {
		return false, errors.New("postgres: invalid security credential")
	}
	if bytes.Equal(p.SenderID, p.RecipientID) {
		return false, store.ErrEqualOSCOREIDs
	}
	if p.SequenceStore != nil {
		return false, errOSCOREWrite
	}
	data, err := json.Marshal(p)
	if err != nil {
		return false, errOSCOREWrite
	}
	tx, err := s.db.Begin()
	if err != nil {
		return false, errOSCOREWrite
	}
	defer tx.Rollback()
	if err := lockCredentialDevice(tx, tenant, endpoint); err != nil {
		return false, err
	}
	var existed bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM security WHERE endpoint=$2) OR EXISTS(SELECT 1 FROM oscore_credentials WHERE tenant=$1 AND endpoint=$2)`, tenant, endpoint).Scan(&existed); err != nil {
		return false, errOSCOREWrite
	}
	_, err = tx.Exec(`INSERT INTO security(endpoint,psk_identity,psk_key,x509,updated_at) VALUES($1,$2,$3,$4,$5)
 ON CONFLICT(endpoint) DO UPDATE SET psk_identity=excluded.psk_identity,psk_key=excluded.psk_key,x509=excluded.x509,updated_at=excluded.updated_at`, endpoint, security.PSKIdentity, security.PSKKey, security.X509, time.Now().UTC())
	var pgerr *pgconn.PgError
	if errors.As(err, &pgerr) && pgerr.Code == "23505" && pgerr.ConstraintName == "security_psk_identity" {
		return false, server.ErrDuplicatePSKIdentity
	}
	if err != nil {
		return false, errOSCOREWrite
	}
	_, err = tx.Exec(`INSERT INTO oscore_credentials
 (tenant,endpoint,params,updated_at,recipient_id,master_secret,id_context,sender_id,salt_sha256,salt_sha384,salt_sha512)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)
 ON CONFLICT(tenant,endpoint) DO UPDATE SET params=excluded.params,updated_at=excluded.updated_at,
 recipient_id=excluded.recipient_id,master_secret=excluded.master_secret,id_context=excluded.id_context,
 sender_id=excluded.sender_id,salt_sha256=excluded.salt_sha256,salt_sha384=excluded.salt_sha384,salt_sha512=excluded.salt_sha512`, tenant, endpoint, data, time.Now().UTC(), nonNilBytes(p.RecipientID), nonNilBytes(p.MasterSecret), nonNilBytes(p.IDContext), nonNilBytes(p.SenderID), oscoreSaltFingerprint(sha256.New, p.MasterSalt, p.MasterSecret), oscoreSaltFingerprint(sha512.New384, p.MasterSalt, p.MasterSecret), oscoreSaltFingerprint(sha512.New, p.MasterSalt, p.MasterSecret))
	if errors.As(err, &pgerr) && pgerr.Code == "23505" {
		if pgerr.ConstraintName == "oscore_recipient" {
			return false, store.ErrDuplicateOSCORERecipient
		}
		if strings.HasPrefix(pgerr.ConstraintName, "oscore_sender_") {
			return false, store.ErrDuplicateOSCORESender
		}
	}
	if err != nil {
		return false, errOSCOREWrite
	}
	if err := tx.Commit(); err != nil {
		return false, errOSCOREWrite
	}
	return existed, nil
}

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
	if err := lockCredentialDevice(tx, tenant, endpoint); err != nil {
		return false, err
	}
	a, err := tx.Exec(`DELETE FROM security WHERE endpoint=$1`, endpoint)
	if err != nil {
		return false, errOSCOREWrite
	}
	b, err := tx.Exec(`DELETE FROM oscore_credentials WHERE tenant=$1 AND endpoint=$2`, tenant, endpoint)
	if err != nil {
		return false, errOSCOREWrite
	}
	na, ea := a.RowsAffected()
	nb, eb := b.RowsAffected()
	if ea != nil || eb != nil {
		return false, errOSCOREWrite
	}
	if err := tx.Commit(); err != nil {
		return false, errOSCOREWrite
	}
	return na+nb > 0, nil
}
