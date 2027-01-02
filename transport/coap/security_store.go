package coap

import (
	"sync"

	"github.com/fiumaralabs/lwm2m/server"
)

// RevokingSecurityStore decorates a store so successful credential mutations
// close established sessions using the previous PSK identity. All mutations
// must use this wrapper; retaining and mutating the underlying store bypasses it.
// Dispatched registration writes are guarded against revocation.
type RevokingSecurityStore struct {
	server.SecurityStore
	mu     sync.Mutex
	revoke func(string)
}

// NewRevokingSecurityStore wraps store and invokes revoke after each successful
// replacement or removal of an existing PSK credential.
func NewRevokingSecurityStore(store server.SecurityStore, revoke func(string)) *RevokingSecurityStore {
	return &RevokingSecurityStore{SecurityStore: store, revoke: revoke}
}

// ByEndpointChecked reports lookup failures of the wrapped store.
func (s *RevokingSecurityStore) ByEndpointChecked(ep string) (server.SecurityInfo, bool, error) {
	return server.CheckedSecurity(s.SecurityStore).ByEndpointChecked(ep)
}

// ByPSKIdentityChecked reports lookup failures of the wrapped store.
func (s *RevokingSecurityStore) ByPSKIdentityChecked(identity string) (server.SecurityInfo, bool, error) {
	return server.CheckedSecurity(s.SecurityStore).ByPSKIdentityChecked(identity)
}

func (s *RevokingSecurityStore) Put(info server.SecurityInfo) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Without the old identity its sessions could not be closed.
	old, ok, err := s.ByEndpointChecked(info.Endpoint)
	if err != nil {
		return err
	}
	if err := s.SecurityStore.Put(info); err != nil {
		return err
	}
	if ok && old.PSKIdentity != "" {
		s.revoke(old.PSKIdentity)
	}
	return nil
}

// Change runs change, which may replace or remove the credential of endpoint in
// the underlying store, such as the delete of its device. If it succeeds, the
// sessions of the previous PSK identity are closed.
func (s *RevokingSecurityStore) Change(endpoint string, change func() error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	old, ok, err := s.ByEndpointChecked(endpoint)
	if err != nil {
		return err
	}
	if err := change(); err != nil {
		return err
	}
	if ok && old.PSKIdentity != "" {
		s.revoke(old.PSKIdentity)
	}
	return nil
}

func (s *RevokingSecurityStore) Remove(endpoint string) (server.SecurityInfo, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	old, ok, err := s.SecurityStore.Remove(endpoint)
	if err != nil {
		return old, false, err
	}
	if ok && old.PSKIdentity != "" {
		s.revoke(old.PSKIdentity)
	}
	return old, ok, nil
}
