package sqlite

import (
	"database/sql"
	"errors"
	"github.com/fiumaralabs/lwm2m/store"
	"time"
)

// DTLSSessions stores unencrypted session secrets in the device database.
type DTLSSessions struct{ db *sql.DB }

func (s *Devices) DTLSSessions() *DTLSSessions { return &DTLSSessions{db: s.db} }
func (s *DTLSSessions) Set(e store.DTLSSession) error {
	if err := store.ValidateDTLSSession(e); err != nil {
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.Exec(`DELETE FROM dtls_session_bindings WHERE id=?`, e.ID); err != nil {
		return err
	}
	if _, err = tx.Exec(`INSERT INTO dtls_sessions(id,secret,identity,expires_ns) VALUES(?,?,?,?) ON CONFLICT(id) DO UPDATE SET secret=excluded.secret,identity=excluded.identity,expires_ns=excluded.expires_ns`, e.ID, e.Secret, e.Identity, e.Expires.UnixNano()); err != nil {
		return err
	}
	return tx.Commit()
}

// validCredential matches the same single-tenant credential snapshot used by the handshake.
const validCredential = `EXISTS (SELECT 1 FROM credential_generations g JOIN security sec ON sec.endpoint=g.endpoint
 WHERE g.tenant=? AND g.endpoint=? AND g.generation=?
 AND NOT EXISTS (SELECT 1 FROM devices d WHERE d.endpoint=g.endpoint AND d.tenant<>g.tenant)
 AND ((sec.psk_identity<>'' AND ?='psk:'||sec.psk_identity) OR (sec.x509 AND ?='x509:'||sec.endpoint)))`

func (s *DTLSSessions) SetBound(tenant, endpoint string, generation [16]byte, e store.DTLSSession) (bool, error) {
	if err := store.ValidateDTLSSession(e); err != nil {
		return false, err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	r, err := tx.Exec(`INSERT INTO dtls_sessions(id,secret,identity,expires_ns) SELECT ?,?,?,? WHERE `+validCredential+` ON CONFLICT(id) DO UPDATE SET secret=excluded.secret,identity=excluded.identity,expires_ns=excluded.expires_ns`, e.ID, e.Secret, e.Identity, e.Expires.UnixNano(), tenant, endpoint, generation[:], e.Identity, e.Identity)
	if err != nil {
		return false, err
	}
	n, err := r.RowsAffected()
	if err != nil || n == 0 {
		return false, err
	}
	if _, err = tx.Exec(`INSERT INTO dtls_session_bindings(id,tenant,endpoint,generation) VALUES(?,?,?,?) ON CONFLICT(id) DO UPDATE SET tenant=excluded.tenant,endpoint=excluded.endpoint,generation=excluded.generation`, e.ID, tenant, endpoint, generation[:]); err != nil {
		return false, err
	}
	if err = tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}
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
func (s *DTLSSessions) get(id []byte, now time.Time, requireBound bool) (store.DTLSSession, string, string, [16]byte, bool, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return store.DTLSSession{}, "", "", [16]byte{}, false, err
	}
	defer tx.Rollback()
	_, err = tx.Exec(`DELETE FROM dtls_sessions WHERE id=? AND (expires_ns<=? OR EXISTS (
 SELECT 1 FROM dtls_session_bindings b WHERE b.id=dtls_sessions.id AND NOT EXISTS (
 SELECT 1 FROM credential_generations g JOIN security sec ON sec.endpoint=g.endpoint
 WHERE g.tenant=b.tenant AND g.endpoint=b.endpoint AND g.generation=b.generation
 AND NOT EXISTS (SELECT 1 FROM devices d WHERE d.endpoint=g.endpoint AND d.tenant<>g.tenant)
 AND ((sec.psk_identity<>'' AND dtls_sessions.identity='psk:'||sec.psk_identity) OR (sec.x509 AND dtls_sessions.identity='x509:'||sec.endpoint)))))`, id, now.UnixNano())
	if err != nil {
		return store.DTLSSession{}, "", "", [16]byte{}, false, err
	}
	var e store.DTLSSession
	var ns int64
	var tenant, endpoint string
	var rawGeneration []byte
	var generation [16]byte
	err = tx.QueryRow(`SELECT s.id,s.secret,s.identity,s.expires_ns,COALESCE(b.tenant,''),COALESCE(b.endpoint,''),b.generation FROM dtls_sessions s LEFT JOIN dtls_session_bindings b ON b.id=s.id WHERE s.id=? AND (?=0 OR b.id IS NOT NULL)`, id, requireBound).Scan(&e.ID, &e.Secret, &e.Identity, &ns, &tenant, &endpoint, &rawGeneration)
	if errors.Is(err, sql.ErrNoRows) {
		if err = tx.Commit(); err != nil {
			return store.DTLSSession{}, "", "", [16]byte{}, false, err
		}
		return store.DTLSSession{}, "", "", [16]byte{}, false, nil
	}
	if err != nil {
		return store.DTLSSession{}, "", "", [16]byte{}, false, err
	}
	if err = tx.Commit(); err != nil {
		return store.DTLSSession{}, "", "", [16]byte{}, false, err
	}
	e.Expires = time.Unix(0, ns)
	copy(generation[:], rawGeneration)
	return e, tenant, endpoint, generation, true, nil
}
func (s *DTLSSessions) Del(id []byte) error {
	_, err := s.db.Exec(`DELETE FROM dtls_sessions WHERE id=?`, id)
	return err
}
func (s *DTLSSessions) DeleteIdentity(identity string) error {
	_, err := s.db.Exec(`DELETE FROM dtls_sessions WHERE identity=?`, identity)
	return err
}
