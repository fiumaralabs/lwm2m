package memory

import (
	"errors"

	"github.com/fiumaralabs/lwm2m/security/oscore"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store"
)

// PutCredentialSet writes both credentials while holding the device lock and
// the OSCORE lock. Direct credential writers use the same respective locks.
func (s *Devices) PutCredentialSet(tenant, endpoint string, security server.SecurityInfo, params oscore.Params) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.records[tenant][endpoint]; !ok {
		return false, store.ErrDeviceNotFound
	}
	if security.Endpoint != endpoint {
		return false, errors.New("memory: invalid security credential")
	}
	s.oscore.mu.Lock()
	defer s.oscore.mu.Unlock()
	key := oscoreKey{tenant, endpoint}
	old, hadOSCORE := s.oscore.records[key]
	_, hadSecurity := s.securityLocked().ByEndpoint(endpoint)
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
	return hadSecurity || hadOSCORE, nil
}
