package store

import (
	"errors"
	"time"
)

// DTLSSession holds sensitive session key material bound to an identity.
// Identity is namespaced as "psk:" + the PSK identity or "x509:" + the
// certificate CN. This prevents cross-mode revocation collisions.
// Storage is not encrypted: protect the database and backups.
type DTLSSession struct {
	ID, Secret []byte
	Identity   string
	Expires    time.Time
}

var ErrInvalidDTLSSession = errors.New("invalid DTLS session")

// DTLSSessionStore returns owned copies. A missing or expired session is a miss.
type DTLSSessionStore interface {
	Set(DTLSSession) error
	Get(id []byte, now time.Time) (DTLSSession, bool, error)
	Del(id []byte) error
	DeleteIdentity(identity string) error
}

// BoundDTLSSessionStore binds a write to the snapshot captured with the handshake credential.
// A false result means the credential, identity, device, or generation no longer matches.
// Legacy Set/Get are unbound and must not be used by a durable PSK listener.
// GetBound returns a miss for unbound, expired or no-longer-valid sessions.
type BoundDTLSSessionStore interface {
	SetBound(tenant, endpoint string, generation [16]byte, session DTLSSession) (bool, error)
	GetBound(id []byte, now time.Time) (DTLSSession, bool, error)
	// GetBoundOwner returns the session and its validated binding in one atomic read.
	GetBoundOwner(id []byte, now time.Time) (DTLSSession, string, string, [16]byte, bool, error)
}

func ValidateDTLSSession(s DTLSSession) error {
	if len(s.ID) == 0 || len(s.Secret) == 0 || s.Identity == "" || s.Expires.IsZero() {
		return ErrInvalidDTLSSession
	}
	return nil
}
