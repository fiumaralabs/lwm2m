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
	_, err := s.db.Exec(`INSERT INTO dtls_sessions(id, secret, identity, expires_ns) VALUES(?,?,?,?) ON CONFLICT(id) DO UPDATE SET secret=excluded.secret, identity=excluded.identity, expires_ns=excluded.expires_ns`, e.ID, e.Secret, e.Identity, e.Expires.UnixNano())
	return err
}
func (s *DTLSSessions) Get(id []byte, now time.Time) (store.DTLSSession, bool, error) {
	// Pruning first ensures expired records are never returned, including at the boundary.
	if _, err := s.db.Exec(`DELETE FROM dtls_sessions WHERE id=? AND expires_ns<=?`, id, now.UnixNano()); err != nil {
		return store.DTLSSession{}, false, err
	}
	var e store.DTLSSession
	var ns int64
	err := s.db.QueryRow(`SELECT id, secret, identity, expires_ns FROM dtls_sessions WHERE id=? AND expires_ns>?`, id, now.UnixNano()).Scan(&e.ID, &e.Secret, &e.Identity, &ns)
	if errors.Is(err, sql.ErrNoRows) {
		return store.DTLSSession{}, false, nil
	}
	if err != nil {
		return store.DTLSSession{}, false, err
	}
	e.Expires = time.Unix(0, ns)
	return e, true, nil
}
func (s *DTLSSessions) Del(id []byte) error {
	_, err := s.db.Exec(`DELETE FROM dtls_sessions WHERE id=?`, id)
	return err
}
func (s *DTLSSessions) DeleteIdentity(identity string) error {
	_, err := s.db.Exec(`DELETE FROM dtls_sessions WHERE identity=?`, identity)
	return err
}
