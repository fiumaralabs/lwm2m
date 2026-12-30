package dtlscoap

import (
	"sync"
	"time"

	"github.com/pion/dtls/v4"
)

// SessionStore keeps DTLS sessions (1.2 sessions, 1.3 tickets) so a client that wakes up on a new
// address can resume with an abbreviated handshake (SEC-11, QM-05). pion
// keeps the PSK identity in the Session and restores it on resumption, and
// does not cache sessions authenticated with a client certificate.
type SessionStore struct {
	mu  sync.Mutex
	m   map[string]sessionEntry
	ttl time.Duration
	max int
	now func() time.Time
}

type sessionEntry struct {
	s       dtls.Session
	expires time.Time
}

// NewSessionStore keeps up to max sessions for ttl each.
func NewSessionStore(ttl time.Duration, max int, now func() time.Time) *SessionStore {
	return &SessionStore{m: map[string]sessionEntry{}, ttl: ttl, max: max, now: now}
}

func (st *SessionStore) Set(key []byte, s dtls.Session) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	now := st.now()
	if len(st.m) >= st.max {
		for k, e := range st.m {
			if now.After(e.expires) {
				delete(st.m, k)
			}
		}
		if len(st.m) >= st.max {
			return nil // ponytail: full, the client just gets a full handshake
		}
	}
	st.m[string(key)] = sessionEntry{s: s, expires: now.Add(st.ttl)}
	return nil
}

func (st *SessionStore) Get(key []byte) (dtls.Session, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	e, ok := st.m[string(key)]
	if !ok || st.now().After(e.expires) {
		delete(st.m, string(key))
		return dtls.Session{}, nil // pion: zero Session = no resumption
	}
	return e.s, nil
}

func (st *SessionStore) Del(key []byte) error {
	st.mu.Lock()
	delete(st.m, string(key))
	st.mu.Unlock()
	return nil
}
