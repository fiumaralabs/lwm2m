package postgres

import (
	"database/sql"
	"errors"
	"time"

	"github.com/fiumaralabs/lwm2m/store"
)

// DTLSSessions stores unencrypted session secrets. Protect the database and backups.
type DTLSSessions struct{ db *sql.DB }

var _ store.DTLSSessionStore = (*DTLSSessions)(nil)
var _ store.BoundDTLSSessionStore = (*DTLSSessions)(nil)

func (s *DTLSSessions) Set(e store.DTLSSession) error {
	if err := store.ValidateDTLSSession(e); err != nil {
		return err
	}
	_, err := s.db.Exec(`INSERT INTO dtls_sessions(id,secret,identity,expires_ns) VALUES($1,$2,$3,$4)
 ON CONFLICT(id) DO UPDATE SET secret=excluded.secret,identity=excluded.identity,expires_ns=excluded.expires_ns,tenant=NULL,endpoint=NULL,generation=NULL`, e.ID, e.Secret, e.Identity, e.Expires.UnixNano())
	return err
}

func (s *DTLSSessions) SetBound(tenant, endpoint string, generation [16]byte, e store.DTLSSession) (bool, error) {
	if err := store.ValidateDTLSSession(e); err != nil {
		return false, err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	// Serialize with generation changes before checking credential ownership.
	var current []byte
	err = tx.QueryRow(`SELECT generation FROM credential_generations WHERE tenant=$1 AND endpoint=$2 FOR UPDATE`, tenant, endpoint).Scan(&current)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	result, err := tx.Exec(`INSERT INTO dtls_sessions(id,secret,identity,expires_ns,tenant,endpoint,generation)
 SELECT $1,$2,$3,$4,$5,$6,$7 WHERE EXISTS (
 SELECT 1 FROM credential_generations g JOIN security sec ON sec.endpoint=g.endpoint
 WHERE g.tenant=$5 AND g.endpoint=$6 AND g.generation=$7
 AND NOT EXISTS (SELECT 1 FROM devices d WHERE d.endpoint=g.endpoint AND d.tenant<>g.tenant)
 AND ((sec.psk_identity<>'' AND $3='psk:'||sec.psk_identity) OR (sec.x509 AND $3='x509:'||sec.endpoint)))
 ON CONFLICT(id) DO UPDATE SET secret=excluded.secret,identity=excluded.identity,expires_ns=excluded.expires_ns,
 tenant=excluded.tenant,endpoint=excluded.endpoint,generation=excluded.generation`, e.ID, e.Secret, e.Identity, e.Expires.UnixNano(), tenant, endpoint, generation[:])
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	if err != nil || n == 0 {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

const validSession = `EXISTS (SELECT 1 FROM credential_generations g JOIN security sec ON sec.endpoint=g.endpoint
 WHERE g.tenant=s.tenant AND g.endpoint=s.endpoint AND g.generation=s.generation
 AND NOT EXISTS (SELECT 1 FROM devices d WHERE d.endpoint=g.endpoint AND d.tenant<>g.tenant)
 AND ((sec.psk_identity<>'' AND s.identity='psk:'||sec.psk_identity) OR (sec.x509 AND s.identity='x509:'||sec.endpoint)))`

func (s *DTLSSessions) Get(id []byte, now time.Time) (store.DTLSSession, bool, error) {
	e, _, _, _, ok, err := s.get(id, now, false)
	return e, ok, err
}

func (s *DTLSSessions) GetBound(id []byte, now time.Time) (store.DTLSSession, bool, error) {
	e, _, _, _, ok, err := s.get(id, now, true)
	return e, ok, err
}

func (s *DTLSSessions) GetBoundOwner(id []byte, now time.Time) (store.DTLSSession, string, string, [16]byte, bool, error) {
	return s.get(id, now, true)
}

func (s *DTLSSessions) get(id []byte, now time.Time, bound bool) (store.DTLSSession, string, string, [16]byte, bool, error) {
	var empty store.DTLSSession
	var generation [16]byte
	_, err := s.db.Exec(`DELETE FROM dtls_sessions s WHERE s.id=$1 AND (s.expires_ns<=$2 OR (s.generation IS NOT NULL AND NOT `+validSession+`))`, id, now.UnixNano())
	if err != nil {
		return empty, "", "", generation, false, err
	}
	var e store.DTLSSession
	var ns int64
	var tenant, endpoint string
	var raw []byte
	err = s.db.QueryRow(`SELECT s.id,s.secret,s.identity,s.expires_ns,COALESCE(s.tenant,''),COALESCE(s.endpoint,''),s.generation
 FROM dtls_sessions s WHERE s.id=$1 AND s.expires_ns>$2 AND (s.generation IS NULL AND NOT $3 OR s.generation IS NOT NULL AND `+validSession+`)`, id, now.UnixNano(), bound).Scan(&e.ID, &e.Secret, &e.Identity, &ns, &tenant, &endpoint, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return empty, "", "", generation, false, nil
	}
	if err != nil {
		return empty, "", "", generation, false, err
	}
	e.Expires = time.Unix(0, ns)
	copy(generation[:], raw)
	return e, tenant, endpoint, generation, true, nil
}

func (s *DTLSSessions) Del(id []byte) error {
	_, err := s.db.Exec(`DELETE FROM dtls_sessions WHERE id=$1`, id)
	return err
}

func (s *DTLSSessions) DeleteIdentity(identity string) error {
	_, err := s.db.Exec(`DELETE FROM dtls_sessions WHERE identity=$1`, identity)
	return err
}
