package postgres

import (
	"database/sql"
	"errors"
	"time"

	"github.com/fiumaralabs/lwm2m/server"
	"github.com/jackc/pgx/v5/pgconn"
)

// SecurityStore persists credentials using the shared pool. PSK keys are
// unencrypted; protect the database and backups. Read errors fail closed.
type SecurityStore struct{ db *sql.DB }

var _ server.SecurityStore = (*SecurityStore)(nil)

func (s *SecurityStore) Put(v server.SecurityInfo) error {
	if len(v.PublicKey) != 0 {
		return server.ErrRPKUnsupported
	}
	_, err := s.db.Exec(`INSERT INTO security(endpoint,psk_identity,psk_key,x509,updated_at) VALUES($1,$2,$3,$4,$5)
 ON CONFLICT(endpoint) DO UPDATE SET psk_identity=excluded.psk_identity,psk_key=excluded.psk_key,x509=excluded.x509,updated_at=excluded.updated_at`, v.Endpoint, v.PSKIdentity, v.PSKKey, v.X509, time.Now().UTC())
	var pgerr *pgconn.PgError
	if errors.As(err, &pgerr) && pgerr.Code == "23505" && pgerr.ConstraintName == "security_psk_identity" {
		return server.ErrDuplicatePSKIdentity
	}
	if err != nil {
		return errors.New("postgres: security credential write failed")
	}
	return nil
}

type securityScanner interface{ Scan(...any) error }

func scanSecurity(row securityScanner) (server.SecurityInfo, error) {
	var v server.SecurityInfo
	err := row.Scan(&v.Endpoint, &v.PSKIdentity, &v.PSKKey, &v.X509, &v.UpdatedAt)
	if err != nil {
		return server.SecurityInfo{}, err
	}
	v.UpdatedAt = v.UpdatedAt.UTC()
	return v, nil
}
func (s *SecurityStore) ByEndpoint(ep string) (server.SecurityInfo, bool) {
	v, ok, _ := s.ByEndpointChecked(ep)
	return v, ok
}

// ByEndpointChecked tells a failed lookup from an endpoint without credentials.
func (s *SecurityStore) ByEndpointChecked(ep string) (server.SecurityInfo, bool, error) {
	return checkedSecurity(s.db.QueryRow(`SELECT endpoint,psk_identity,psk_key,x509,updated_at FROM security WHERE endpoint=$1`, ep))
}

func checkedSecurity(row securityScanner) (server.SecurityInfo, bool, error) {
	v, err := scanSecurity(row)
	if errors.Is(err, sql.ErrNoRows) {
		return v, false, nil
	}
	return v, err == nil, unavailable("security lookup", err)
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
	return checkedSecurity(s.db.QueryRow(`SELECT endpoint,psk_identity,psk_key,x509,updated_at FROM security WHERE psk_identity=$1`, id))
}
func (s *SecurityStore) Remove(ep string) (server.SecurityInfo, bool, error) {
	v, err := scanSecurity(s.db.QueryRow(`DELETE FROM security WHERE endpoint=$1 RETURNING endpoint,psk_identity,psk_key,x509,updated_at`, ep))
	if errors.Is(err, sql.ErrNoRows) {
		return server.SecurityInfo{}, false, nil
	}
	if err != nil {
		return server.SecurityInfo{}, false, errors.New("postgres: security credential removal failed")
	}
	return v, true, nil
}
func (s *SecurityStore) All() []server.SecurityInfo {
	rows, err := s.db.Query(`SELECT endpoint,psk_identity,psk_key,x509,updated_at FROM security ORDER BY endpoint`)
	if err != nil {
		return nil
	}
	defer rows.Close()
	out := make([]server.SecurityInfo, 0)
	for rows.Next() {
		v, err := scanSecurity(rows)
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
