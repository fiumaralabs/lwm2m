package server_test

import (
	"fmt"
	"sync/atomic"
	"testing"

	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/testclient"
)

// outageStore is a MemoryStore whose checked methods fail while down.
type outageStore struct {
	*server.MemoryStore
	down atomic.Bool
}

func (s *outageStore) err() error {
	if s.down.Load() {
		return fmt.Errorf("backend: %w", server.ErrRegistrationUnavailable)
	}
	return nil
}

func (s *outageStore) AddChecked(r *server.Registration) (*server.Registration, error) {
	if err := s.err(); err != nil {
		return nil, err
	}
	return s.Add(r), nil
}

func (s *outageStore) ByIDChecked(id string) (*server.Registration, bool, error) {
	r, ok := s.ByID(id)
	return r, ok, s.err()
}

func (s *outageStore) ByEndpointChecked(ep string) (*server.Registration, bool, error) {
	r, ok := s.ByEndpoint(ep)
	return r, ok, s.err()
}

func (s *outageStore) UpdateChecked(r *server.Registration) (bool, error) {
	if err := s.err(); err != nil {
		return false, err
	}
	return s.Update(r), nil
}

func (s *outageStore) RemoveChecked(id string) (*server.Registration, bool, error) {
	if err := s.err(); err != nil {
		return nil, false, err
	}
	r, ok := s.Remove(id)
	return r, ok, nil
}

func (s *outageStore) AllChecked() ([]*server.Registration, error) { return s.All(), s.err() }

type outageSecurity struct {
	server.SecurityStore
	down atomic.Bool
}

func (s *outageSecurity) ByEndpointChecked(ep string) (server.SecurityInfo, bool, error) {
	if s.down.Load() {
		return server.SecurityInfo{}, false, server.ErrRegistrationUnavailable
	}
	si, ok := s.ByEndpoint(ep)
	return si, ok, nil
}

func (s *outageSecurity) ByPSKIdentityChecked(id string) (server.SecurityInfo, bool, error) {
	si, ok := s.ByPSKIdentity(id)
	return si, ok, nil
}

func TestStoreOutageAnswersUnavailable(t *testing.T) {
	store := &outageStore{MemoryStore: server.NewMemoryStore()}
	h := newHarness(t, func(c *server.Config) { c.Store = store })
	client := h.registered("known")

	store.down.Store(true)
	r, err := h.device(testclient.Config{Endpoint: "new"}).Register(h.ctx)
	mustCode(t, r, err, "5.03")
	r, err = client.Update(h.ctx, nil, nil)
	mustCode(t, r, err, "5.03")
	r, err = client.Deregister(h.ctx)
	mustCode(t, r, err, "5.03")

	store.down.Store(false)
	r, err = client.Update(h.ctx, nil, nil)
	mustCode(t, r, err, "2.04")
}

// SEC-07 cannot be checked without the credentials, so a NoSec client must not
// be let in while they are unreadable.
func TestSecurityOutageAnswersUnavailable(t *testing.T) {
	security := &outageSecurity{SecurityStore: server.NewMemorySecurityStore()}
	h := newHarness(t, func(c *server.Config) { c.Security = security })
	security.down.Store(true)
	client := h.device(testclient.Config{Endpoint: "secured"})
	r, err := client.Register(h.ctx)
	mustCode(t, r, err, "5.03")
	security.down.Store(false)
	r, err = client.Register(h.ctx)
	mustCode(t, r, err, "2.01")
}
