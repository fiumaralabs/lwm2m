package postgres

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/sha512"
	"database/sql"
	"encoding/json"
	"errors"
	"hash"
	"strings"
	"time"

	"github.com/fiumaralabs/lwm2m/security/oscore"
	"github.com/fiumaralabs/lwm2m/store"
	"github.com/jackc/pgx/v5/pgconn"
)

// OSCORECredentials persists unencrypted credentials. Protect the database and backups.
type OSCORECredentials struct {
	db      *pool
	devices *Devices
}

var _ store.OSCORECredentials = (*OSCORECredentials)(nil)
var errOSCOREWrite = errors.New("postgres: OSCORE credential write failed")

type oscoreScanner interface{ Scan(...any) error }

func scanOSCORE(row oscoreScanner) (store.OSCORECredential, error) {
	var c store.OSCORECredential
	var data []byte
	if err := row.Scan(&data, &c.UpdatedAt); err != nil {
		return c, err
	}
	if err := json.Unmarshal(data, &c.Params); err != nil {
		return store.OSCORECredential{}, err
	}
	c.UpdatedAt = c.UpdatedAt.UTC()
	return c, nil
}
func (s *OSCORECredentials) Get(tenant, endpoint string) (store.OSCORECredential, bool) {
	c, ok, _ := s.GetChecked(tenant, endpoint)
	return c, ok
}

// GetChecked is Get with store failures reported.
func (s *OSCORECredentials) GetChecked(tenant, endpoint string) (store.OSCORECredential, bool, error) {
	c, err := scanOSCORE(s.db.QueryRow(`SELECT params,updated_at FROM oscore_credentials WHERE tenant=$1 AND endpoint=$2`, tenant, endpoint))
	if errors.Is(err, sql.ErrNoRows) {
		return store.OSCORECredential{}, false, nil
	}
	return c, err == nil, err
}

// Salt fingerprints follow the existing conservative cross-algorithm uniqueness rule.
func oscoreSaltFingerprint(newHash func() hash.Hash, salt, secret []byte) []byte {
	h := hmac.New(newHash, salt)
	_, _ = h.Write(secret)
	return h.Sum(nil)
}
func nonNilBytes(b []byte) []byte {
	if b == nil {
		return []byte{}
	}
	return b
}
func (s *OSCORECredentials) Put(tenant, endpoint string, p oscore.Params) (bool, error) {
	if s.devices != nil && s.devices.credentialCommitBarrier != nil {
		s.devices.credentialCommitBarrier.Lock()
		defer s.devices.credentialCommitBarrier.Unlock()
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
	var inserted bool
	err = s.db.QueryRow(`INSERT INTO oscore_credentials
 (tenant,endpoint,params,updated_at,recipient_id,master_secret,id_context,sender_id,salt_sha256,salt_sha384,salt_sha512)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)
 ON CONFLICT(tenant,endpoint) DO UPDATE SET params=excluded.params,updated_at=excluded.updated_at,
 recipient_id=excluded.recipient_id,master_secret=excluded.master_secret,id_context=excluded.id_context,
 sender_id=excluded.sender_id,salt_sha256=excluded.salt_sha256,salt_sha384=excluded.salt_sha384,salt_sha512=excluded.salt_sha512
 RETURNING (xmax = 0)`, tenant, endpoint, data, time.Now().UTC(), nonNilBytes(p.RecipientID), nonNilBytes(p.MasterSecret), nonNilBytes(p.IDContext), nonNilBytes(p.SenderID),
		oscoreSaltFingerprint(sha256.New, p.MasterSalt, p.MasterSecret), oscoreSaltFingerprint(sha512.New384, p.MasterSalt, p.MasterSecret), oscoreSaltFingerprint(sha512.New, p.MasterSalt, p.MasterSecret)).Scan(&inserted)
	var pgerr *pgconn.PgError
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
	return !inserted, nil
}
func (s *OSCORECredentials) Delete(tenant, endpoint string) bool {
	if s.devices != nil && s.devices.credentialCommitBarrier != nil {
		s.devices.credentialCommitBarrier.Lock()
		defer s.devices.credentialCommitBarrier.Unlock()
	}
	r, err := s.db.Exec(`DELETE FROM oscore_credentials WHERE tenant=$1 AND endpoint=$2`, tenant, endpoint)
	if err != nil {
		return false
	}
	n, err := r.RowsAffected()
	return err == nil && n > 0
}
func (s *OSCORECredentials) All() []store.OSCORECredentialRecord {
	rows, err := s.db.Query(`SELECT tenant,endpoint,params,updated_at FROM oscore_credentials ORDER BY tenant,endpoint`)
	if err != nil {
		return nil
	}
	defer rows.Close()
	out := make([]store.OSCORECredentialRecord, 0)
	for rows.Next() {
		var r store.OSCORECredentialRecord
		var data []byte
		if rows.Scan(&r.Tenant, &r.Endpoint, &data, &r.Credential.UpdatedAt) != nil || json.Unmarshal(data, &r.Credential.Params) != nil {
			return nil
		}
		r.Credential.UpdatedAt = r.Credential.UpdatedAt.UTC()
		out = append(out, r)
	}
	if rows.Err() != nil {
		return nil
	}
	return out
}
