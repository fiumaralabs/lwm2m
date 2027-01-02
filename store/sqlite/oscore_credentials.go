package sqlite

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/sha512"
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"hash"
	"time"

	"github.com/fiumaralabs/lwm2m/security/oscore"
	"github.com/fiumaralabs/lwm2m/store"
)

//go:embed 038_oscore_credentials.sql
var oscoreCredentialsMigration string

// Register the additive migration alongside the existing OSCORE migration. Both
// remain idempotent while the lower schema versions are reserved.
func init() { oscoreSequencesMigration += "\n" + oscoreCredentialsMigration }

type oscoreCredentials struct {
	db      *sql.DB
	devices *Devices
}

// OSCORECredentials returns the device store's persistent credential store.
// Its writes use the device store's configured notification commit barrier.
func OSCORECredentials(s *Devices) store.OSCORECredentials {
	return &oscoreCredentials{db: s.db, devices: s}
}
func (s *Devices) OwnsOSCORECredentials(c store.OSCORECredentials) bool {
	v, ok := c.(*oscoreCredentials)
	return ok && v.db == s.db
}

var errOSCOREWrite = errors.New("sqlite: OSCORE credential write failed")

type oscoreScanner interface{ Scan(...any) error }

func scanOSCORE(row oscoreScanner) (store.OSCORECredential, error) {
	var c store.OSCORECredential
	var data []byte
	var stamp string
	if err := row.Scan(&data, &stamp); err != nil {
		return c, err
	}
	if err := json.Unmarshal(data, &c.Params); err != nil {
		return c, err
	}
	var err error
	c.UpdatedAt, err = time.Parse(time.RFC3339Nano, stamp)
	return c, err
}
func (s *oscoreCredentials) Get(tenant, endpoint string) (store.OSCORECredential, bool) {
	c, ok, _ := s.GetChecked(tenant, endpoint)
	return c, ok
}

// GetChecked is Get with store failures reported.
func (s *oscoreCredentials) GetChecked(tenant, endpoint string) (store.OSCORECredential, bool, error) {
	c, err := scanOSCORE(s.db.QueryRow("SELECT params,updated_at FROM oscore_credentials WHERE tenant=? AND endpoint=?", tenant, endpoint))
	if errors.Is(err, sql.ErrNoRows) {
		return store.OSCORECredential{}, false, nil
	}
	return c, err == nil, err
}
func sameOSCORESalt(secret, a, b []byte) bool {
	for _, newHash := range []func() hash.Hash{sha256.New, sha512.New384, sha512.New} {
		x, y := hmac.New(newHash, a), hmac.New(newHash, b)
		x.Write(secret)
		y.Write(secret)
		if hmac.Equal(x.Sum(nil), y.Sum(nil)) {
			return true
		}
	}
	return false
}
func (s *oscoreCredentials) Put(tenant, endpoint string, p oscore.Params) (bool, error) {
	if s.devices != nil && s.devices.credentialCommitBarrier != nil {
		s.devices.credentialCommitBarrier.Lock()
		defer s.devices.credentialCommitBarrier.Unlock()
	}
	tx, err := s.db.Begin()
	if err != nil {
		return false, errOSCOREWrite
	}
	defer tx.Rollback()
	existed, err := putOSCORETx(tx, tenant, endpoint, p)
	if err != nil {
		return false, err
	}
	if tx.Commit() != nil {
		return false, errOSCOREWrite
	}
	return existed, nil
}

// putOSCORETx applies the same validation for standalone and combined writes.
// The caller commits or rolls back the transaction.
func putOSCORETx(tx *sql.Tx, tenant, endpoint string, p oscore.Params) (bool, error) {
	if bytes.Equal(p.SenderID, p.RecipientID) {
		return false, store.ErrEqualOSCOREIDs
	}
	// A live sequence store is process-local and cannot be serialized.
	if p.SequenceStore != nil {
		return false, errOSCOREWrite
	}
	data, err := json.Marshal(p)
	if err != nil {
		return false, errOSCOREWrite
	}
	// Acquire the database write lock before checking uniqueness. This serializes
	// writers across independent SQLite connections as well as goroutines.
	if _, err = tx.Exec("UPDATE oscore_credentials SET updated_at=updated_at WHERE 0"); err != nil {
		return false, errOSCOREWrite
	}
	rows, err := tx.Query("SELECT tenant,endpoint,params,updated_at FROM oscore_credentials")
	if err != nil {
		return false, errOSCOREWrite
	}
	existed := false
	for rows.Next() {
		var t, e, stamp string
		var raw []byte
		var other oscore.Params
		if rows.Scan(&t, &e, &raw, &stamp) != nil || json.Unmarshal(raw, &other) != nil {
			rows.Close()
			return false, errOSCOREWrite
		}
		if t == tenant && e == endpoint {
			existed = true
			continue
		}
		if bytes.Equal(other.RecipientID, p.RecipientID) {
			rows.Close()
			return false, store.ErrDuplicateOSCORERecipient
		}
		if bytes.Equal(other.MasterSecret, p.MasterSecret) && bytes.Equal(other.IDContext, p.IDContext) && bytes.Equal(other.SenderID, p.SenderID) && sameOSCORESalt(p.MasterSecret, other.MasterSalt, p.MasterSalt) {
			rows.Close()
			return false, store.ErrDuplicateOSCORESender
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return false, errOSCOREWrite
	}
	_, err = tx.Exec(`INSERT INTO oscore_credentials(tenant,endpoint,params,updated_at) VALUES(?,?,?,?) ON CONFLICT(tenant,endpoint) DO UPDATE SET params=excluded.params,updated_at=excluded.updated_at`, tenant, endpoint, data, time.Now().UTC().Format(time.RFC3339Nano))
	if err != nil {
		return false, errOSCOREWrite
	}
	return existed, nil
}
func (s *oscoreCredentials) Delete(tenant, endpoint string) bool {
	if s.devices != nil && s.devices.credentialCommitBarrier != nil {
		s.devices.credentialCommitBarrier.Lock()
		defer s.devices.credentialCommitBarrier.Unlock()
	}
	r, err := s.db.Exec("DELETE FROM oscore_credentials WHERE tenant=? AND endpoint=?", tenant, endpoint)
	if err != nil {
		return false
	}
	n, err := r.RowsAffected()
	return err == nil && n > 0
}
func (s *oscoreCredentials) All() []store.OSCORECredentialRecord {
	records, _ := s.all()
	return records
}

// AllOSCORECredentials reads all credentials and reports storage failures.
func AllOSCORECredentials(s *Devices) ([]store.OSCORECredentialRecord, error) {
	return (&oscoreCredentials{db: s.db}).all()
}

func (s *oscoreCredentials) all() ([]store.OSCORECredentialRecord, error) {
	rows, err := s.db.Query("SELECT tenant,endpoint,params,updated_at FROM oscore_credentials ORDER BY tenant,endpoint")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]store.OSCORECredentialRecord, 0)
	for rows.Next() {
		var r store.OSCORECredentialRecord
		var raw []byte
		var stamp string
		if err := rows.Scan(&r.Tenant, &r.Endpoint, &raw, &stamp); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &r.Credential.Params); err != nil {
			return nil, err
		}
		r.Credential.UpdatedAt, err = time.Parse(time.RFC3339Nano, stamp)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}
