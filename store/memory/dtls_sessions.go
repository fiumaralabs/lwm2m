package memory

import (
	"bytes"
	"sync"
	"time"

	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store"
)

type DTLSSessions struct {
	mu      *sync.RWMutex
	entries map[string]store.DTLSSession
}

func NewDTLSSessions() *DTLSSessions {
	return &DTLSSessions{mu: &sync.RWMutex{}, entries: map[string]store.DTLSSession{}}
}

// DTLSSessionStore shares the device and credential transaction lock.
func (s *Devices) DTLSSessionStore() store.DTLSSessionStore {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.dtls == nil {
		s.dtls = &DTLSSessions{mu: &s.mu, entries: map[string]store.DTLSSession{}}
	}
	return s.dtls
}

func (s *Devices) revokeDTLSLocked(v server.SecurityInfo) {
	if s.dtls == nil {
		return
	}
	for id, e := range s.dtls.entries {
		if v.PSKIdentity != "" && e.Identity == "psk:"+v.PSKIdentity || v.X509 && e.Identity == "x509:"+v.Endpoint {
			delete(s.dtls.entries, id)
		}
	}
}
func cloneSession(s store.DTLSSession) store.DTLSSession {
	s.ID = bytes.Clone(s.ID)
	s.Secret = bytes.Clone(s.Secret)
	return s
}
func (s *DTLSSessions) Set(e store.DTLSSession) error {
	if err := store.ValidateDTLSSession(e); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.entries[string(e.ID)] = cloneSession(e)
	return nil
}
func (s *DTLSSessions) Get(id []byte, now time.Time) (store.DTLSSession, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.entries[string(id)]
	if ok && !now.Before(e.Expires) {
		delete(s.entries, string(id))
		ok = false
	}
	if !ok {
		return store.DTLSSession{}, false, nil
	}
	return cloneSession(e), true, nil
}
func (s *DTLSSessions) Del(id []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.entries, string(id))
	return nil
}
func (s *DTLSSessions) DeleteIdentity(identity string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, e := range s.entries {
		if e.Identity == identity {
			delete(s.entries, k)
		}
	}
	return nil
}
