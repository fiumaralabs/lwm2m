package memory

import (
	"errors"

	"github.com/fiumaralabs/lwm2m/security/oscore"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store"
)

// DeleteCredentialSet revokes both credentials under the device store lock.
func (s *Devices) DeleteCredentialSet(tenant, endpoint string) (bool, error) {
	if s.CredentialCommitBarrier != nil {
		s.CredentialCommitBarrier.Lock()
		defer s.CredentialCommitBarrier.Unlock()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.records[tenant][endpoint]; !ok {
		return false, store.ErrDeviceNotFound
	}
	for owner, records := range s.records {
		if _, duplicate := records[endpoint]; owner != tenant && duplicate {
			return false, errors.New("memory: ambiguous security credential owner")
		}
	}
	old, hadSecurity, err := s.securityLocked().Remove(endpoint)
	if err != nil {
		return false, err
	}
	if hadSecurity {
		s.revokeDTLSLocked(old)
	}
	hadOSCORE := s.oscore.Delete(tenant, endpoint)
	if hadSecurity || hadOSCORE {
		s.bumpCredentialLocked(tenant, endpoint)
	}
	return hadSecurity || hadOSCORE, nil
}

// PutCredentialSet writes both credentials under the device store lock.
func (s *Devices) PutCredentialSet(tenant, endpoint string, security server.SecurityInfo, params oscore.Params) (bool, error) {
	if s.CredentialCommitBarrier != nil {
		s.CredentialCommitBarrier.Lock()
		defer s.CredentialCommitBarrier.Unlock()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.records[tenant][endpoint]; !ok {
		return false, store.ErrDeviceNotFound
	}
	if security.Endpoint != endpoint {
		return false, errors.New("memory: invalid security credential")
	}
	for owner, records := range s.records {
		if _, duplicate := records[endpoint]; owner != tenant && duplicate {
			return false, errors.New("memory: ambiguous security credential owner")
		}
	}
	key := oscoreKey{tenant, endpoint}
	old, hadOSCORE := s.oscore.records[key]
	oldSecurity, hadSecurity := s.securityLocked().ByEndpoint(endpoint)
	if _, err := s.oscore.putLocked(tenant, endpoint, params); err != nil {
		return false, err
	}
	if err := s.securityLocked().Put(copySecurity(security)); err != nil {
		if hadOSCORE {
			s.oscore.records[key] = old
		} else {
			delete(s.oscore.records, key)
		}
		return false, err
	}
	if hadSecurity {
		s.revokeDTLSLocked(oldSecurity)
	}
	s.bumpCredentialLocked(tenant, endpoint)
	return hadSecurity || hadOSCORE, nil
}
