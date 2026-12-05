package memory

import (
	"crypto/rand"
	"errors"

	"github.com/fiumaralabs/lwm2m/security/oscore"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store"
)

// OSCORECredentialSnapshot reads the credential and its generation under one lock.
func (s *Devices) OSCORECredentialSnapshot(tenant, endpoint string) (oscore.Params, [16]byte, bool, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if _, ok := s.records[tenant][endpoint]; !ok {
		return oscore.Params{}, [16]byte{}, false, store.ErrDeviceNotFound
	}
	c, ok := s.oscore.Get(tenant, endpoint)
	return c.Params, s.generations[oscoreKey{tenant, endpoint}], ok, nil
}

// bumpCredentialLocked must hold the device lock.
func (s *Devices) bumpCredentialLocked(tenant, endpoint string) {
	if s.generations == nil {
		s.generations = make(map[oscoreKey][16]byte)
	}
	var g [16]byte
	if _, err := rand.Read(g[:]); err != nil {
		panic("memory: credential generation unavailable")
	}
	s.generations[oscoreKey{tenant, endpoint}] = g
}

func (s *Devices) bumpEndpointLocked(endpoint string) {
	for tenant, records := range s.records {
		if _, ok := records[endpoint]; ok {
			s.bumpCredentialLocked(tenant, endpoint)
		}
	}
}

func (s *Devices) CredentialSnapshot(tenant, endpoint string) (server.SecurityInfo, [16]byte, bool, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if _, ok := s.records[tenant][endpoint]; !ok {
		return server.SecurityInfo{}, [16]byte{}, false, store.ErrDeviceNotFound
	}
	var sec server.SecurityInfo
	var ok bool
	if s.security != nil {
		sec, ok = s.security.ByEndpoint(endpoint)
	}
	if ok {
		for owner, records := range s.records {
			if _, duplicate := records[endpoint]; owner != tenant && duplicate {
				return server.SecurityInfo{}, [16]byte{}, false, errors.New("memory: ambiguous security credential owner")
			}
		}
	}
	return copySecurity(sec), s.generations[oscoreKey{tenant, endpoint}], ok, nil
}
