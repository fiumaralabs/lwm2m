package memory

import (
	"bytes"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store"
	"sync"
	"time"
)

type sessionBinding struct {
	tenant, endpoint string
	generation       [16]byte
}
type DTLSSessions struct {
	mu       *sync.RWMutex
	entries  map[string]store.DTLSSession
	owners   *Devices
	bindings map[string]sessionBinding
}

func NewDTLSSessions() *DTLSSessions {
	return &DTLSSessions{mu: &sync.RWMutex{}, entries: map[string]store.DTLSSession{}}
}

// DTLSSessionStore shares the device and credential transaction lock.
func (s *Devices) DTLSSessionStore() store.DTLSSessionStore {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.dtls == nil {
		s.dtls = &DTLSSessions{mu: &s.mu, entries: map[string]store.DTLSSession{}, owners: s, bindings: map[string]sessionBinding{}}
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
			delete(s.dtls.bindings, id)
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
	delete(s.bindings, string(e.ID))
	return nil
}
func (s *DTLSSessions) validBinding(b sessionBinding, identity string) bool {
	d := s.owners
	if d == nil || d.generations[oscoreKey{b.tenant, b.endpoint}] != b.generation {
		return false
	}
	if _, ok := d.records[b.tenant][b.endpoint]; !ok || d.security == nil {
		return false
	}
	for tenant, records := range d.records {
		if tenant != b.tenant {
			if _, ok := records[b.endpoint]; ok {
				return false
			}
		}
	}
	sec, ok := d.security.ByEndpoint(b.endpoint)
	return ok && ((sec.PSKIdentity != "" && identity == "psk:"+sec.PSKIdentity) || (sec.X509 && identity == "x509:"+sec.Endpoint))
}
func (s *DTLSSessions) SetBound(tenant, endpoint string, generation [16]byte, e store.DTLSSession) (bool, error) {
	if err := store.ValidateDTLSSession(e); err != nil {
		return false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	b := sessionBinding{tenant, endpoint, generation}
	if !s.validBinding(b, e.Identity) {
		return false, nil
	}
	s.entries[string(e.ID)] = cloneSession(e)
	s.bindings[string(e.ID)] = b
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
	s.mu.Lock()
	defer s.mu.Unlock()
	key := string(id)
	e, ok := s.entries[key]
	b, bound := s.bindings[key]
	if ok && (!now.Before(e.Expires) || bound && !s.validBinding(b, e.Identity)) {
		delete(s.entries, key)
		delete(s.bindings, key)
		ok = false
	}
	if !ok || (requireBound && !bound) {
		return store.DTLSSession{}, "", "", [16]byte{}, false, nil
	}
	return cloneSession(e), b.tenant, b.endpoint, b.generation, true, nil
}
func (s *DTLSSessions) Del(id []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.entries, string(id))
	delete(s.bindings, string(id))
	return nil
}
func (s *DTLSSessions) DeleteIdentity(identity string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, e := range s.entries {
		if e.Identity == identity {
			delete(s.entries, k)
			delete(s.bindings, k)
		}
	}
	return nil
}
