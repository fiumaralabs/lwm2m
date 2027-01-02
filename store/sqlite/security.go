package sqlite

import (
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"time"

	"github.com/fiumaralabs/lwm2m/server"
	sqlite3 "modernc.org/sqlite"
	sqlite3lib "modernc.org/sqlite/lib"
)

// SecurityStore persists server credentials in the same database as Devices.
// PSK keys are stored unencrypted; protect the database and its backups.
// ByEndpoint and ByPSKIdentity find nothing when the database fails; use the
// Checked methods to tell that from no credential. All returns nil then.
//
//go:embed 015_security_updated_at.sql
var securityUpdatedAtMigration string

type SecurityStore struct{ db *sql.DB }

func (s *Devices) Security() *SecurityStore { return &SecurityStore{db: s.db} }

// OwnsSecurity reports whether security shares this device store's database.
func (s *Devices) OwnsSecurity(security server.SecurityStore) bool {
	other, ok := security.(*SecurityStore)
	return ok && other != nil && other.db == s.db
}

func (s *SecurityStore) Put(si server.SecurityInfo) error {
	if len(si.PublicKey) != 0 {
		return server.ErrRPKUnsupported
	}
	// A single statement makes replacement and the uniqueness check atomic.
	var endpoint string
	err := s.db.QueryRow(`INSERT INTO security(endpoint,psk_identity,psk_key,x509,updated_at) VALUES(?,?,?,?,?)
 ON CONFLICT(endpoint) DO UPDATE SET psk_identity=excluded.psk_identity,psk_key=excluded.psk_key,x509=excluded.x509,updated_at=excluded.updated_at
 ON CONFLICT DO NOTHING RETURNING endpoint`, si.Endpoint, si.PSKIdentity, si.PSKKey, si.X509, time.Now().UTC().Format(time.RFC3339Nano)).Scan(&endpoint)
	if errors.Is(err, sql.ErrNoRows) {
		return server.ErrDuplicatePSKIdentity
	}
	var sqliteErr *sqlite3.Error
	if errors.As(err, &sqliteErr) && sqliteErr.Code() == sqlite3lib.SQLITE_CONSTRAINT_UNIQUE {
		return server.ErrDuplicatePSKIdentity
	}
	// Do not return database errors that may contain credential values.
	if err != nil {
		return errors.New("sqlite: security credential write failed")
	}
	return nil
}

type securityScanner interface{ Scan(...any) error }

func scanSecurityError(row securityScanner) (server.SecurityInfo, error) {
	var v server.SecurityInfo
	var updated string
	if err := row.Scan(&v.Endpoint, &v.PSKIdentity, &v.PSKKey, &v.X509, &updated); err != nil {
		return server.SecurityInfo{}, err
	}
	if updated != "" {
		var err error
		v.UpdatedAt, err = time.Parse(time.RFC3339Nano, updated)
		if err != nil {
			return server.SecurityInfo{}, err
		}
		v.UpdatedAt = v.UpdatedAt.UTC()
	}
	return v, nil
}

// errSecurityLookup has no cause: a database error may contain credential values.
var errSecurityLookup = fmt.Errorf("sqlite: security credential lookup failed: %w", server.ErrRegistrationUnavailable)

func checkedSecurity(row securityScanner) (server.SecurityInfo, bool, error) {
	v, err := scanSecurityError(row)
	if errors.Is(err, sql.ErrNoRows) {
		return server.SecurityInfo{}, false, nil
	}
	if err != nil {
		return server.SecurityInfo{}, false, errSecurityLookup
	}
	return v, true, nil
}
func (s *SecurityStore) ByEndpoint(ep string) (server.SecurityInfo, bool) {
	v, ok, _ := s.ByEndpointChecked(ep)
	return v, ok
}

// ByEndpointChecked tells a failed lookup from an endpoint without credentials.
func (s *SecurityStore) ByEndpointChecked(ep string) (server.SecurityInfo, bool, error) {
	return checkedSecurity(s.db.QueryRow("SELECT endpoint,psk_identity,psk_key,x509,updated_at FROM security WHERE endpoint=?", ep))
}
func (s *SecurityStore) ByPSKIdentity(id string) (server.SecurityInfo, bool) {
	v, ok, _ := s.ByPSKIdentityChecked(id)
	return v, ok
}

// ByPSKIdentityChecked tells a failed lookup from an unknown identity.
func (s *SecurityStore) ByPSKIdentityChecked(id string) (server.SecurityInfo, bool, error) {
	if id == "" {
		return server.SecurityInfo{}, false, nil
	}
	return checkedSecurity(s.db.QueryRow("SELECT endpoint,psk_identity,psk_key,x509,updated_at FROM security WHERE psk_identity=?", id))
}
func (s *SecurityStore) Remove(ep string) (server.SecurityInfo, bool, error) {
	v, err := scanSecurityError(s.db.QueryRow("DELETE FROM security WHERE endpoint=? RETURNING endpoint,psk_identity,psk_key,x509,updated_at", ep))
	if errors.Is(err, sql.ErrNoRows) {
		return server.SecurityInfo{}, false, nil
	}
	if err != nil {
		return server.SecurityInfo{}, false, errors.New("sqlite: security credential removal failed")
	}
	return v, true, nil
}
func (s *SecurityStore) All() []server.SecurityInfo {
	rows, err := s.db.Query("SELECT endpoint,psk_identity,psk_key,x509,updated_at FROM security ORDER BY endpoint")
	if err != nil {
		return nil
	}
	defer rows.Close()
	out := make([]server.SecurityInfo, 0)
	for rows.Next() {
		v, err := scanSecurityError(rows)
		if err != nil {
			return nil
		}
		out = append(out, v)
	}
	if rows.Err() != nil {
		return nil
	}
	return out
}

var (
	_ server.SecurityStore        = (*SecurityStore)(nil)
	_ server.CheckedSecurityStore = (*SecurityStore)(nil)
)
