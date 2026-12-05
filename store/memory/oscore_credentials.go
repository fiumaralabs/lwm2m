package memory

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/sha512"
	"hash"
	"sync"
	"time"

	"github.com/fiumaralabs/lwm2m/security/oscore"
	"github.com/fiumaralabs/lwm2m/store"
)

type oscoreKey struct{ tenant, endpoint string }

// OSCORECredentials returns the store owned by the device store.
func (s *Devices) OSCORECredentials() store.OSCORECredentials { return deviceOSCORE{s} }
func (s *Devices) OwnsOSCORECredentials(c store.OSCORECredentials) bool {
	v, ok := c.(deviceOSCORE)
	return ok && v.devices == s
}

type deviceOSCORE struct{ devices *Devices }

func (s deviceOSCORE) Get(tenant, endpoint string) (store.OSCORECredential, bool) {
	s.devices.mu.RLock()
	defer s.devices.mu.RUnlock()
	return s.devices.oscore.Get(tenant, endpoint)
}
func (s deviceOSCORE) Put(tenant, endpoint string, p oscore.Params) (bool, error) {
	if s.devices.CredentialCommitBarrier != nil {
		s.devices.CredentialCommitBarrier.Lock()
		defer s.devices.CredentialCommitBarrier.Unlock()
	}
	s.devices.mu.Lock()
	defer s.devices.mu.Unlock()
	existed, err := s.devices.oscore.Put(tenant, endpoint, p)
	if err == nil {
		s.devices.bumpCredentialLocked(tenant, endpoint)
	}
	return existed, err
}
func (s deviceOSCORE) Delete(tenant, endpoint string) bool {
	if s.devices.CredentialCommitBarrier != nil {
		s.devices.CredentialCommitBarrier.Lock()
		defer s.devices.CredentialCommitBarrier.Unlock()
	}
	s.devices.mu.Lock()
	defer s.devices.mu.Unlock()
	ok := s.devices.oscore.Delete(tenant, endpoint)
	if ok {
		s.devices.bumpCredentialLocked(tenant, endpoint)
	}
	return ok
}
func (s deviceOSCORE) All() []store.OSCORECredentialRecord {
	s.devices.mu.RLock()
	defer s.devices.mu.RUnlock()
	return s.devices.oscore.All()
}

// OSCORECredentials is a zero-value-ready in-memory OSCORE credential store.
type OSCORECredentials struct {
	mu      sync.RWMutex
	records map[oscoreKey]store.OSCORECredential
}

func cloneOSCORE(p oscore.Params) oscore.Params {
	p.MasterSecret = bytes.Clone(p.MasterSecret)
	p.MasterSalt = bytes.Clone(p.MasterSalt)
	p.SenderID = bytes.Clone(p.SenderID)
	p.RecipientID = bytes.Clone(p.RecipientID)
	p.IDContext = bytes.Clone(p.IDContext)
	return p
}

func (s *OSCORECredentials) Get(tenant, endpoint string) (store.OSCORECredential, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	c, ok := s.records[oscoreKey{tenant, endpoint}]
	c.Params = cloneOSCORE(c.Params)
	return c, ok
}

// equivalentSalt reports whether either supported HKDF can produce the same
// extract output. HMAC pads short keys and hashes oversized keys, so comparing
// the salt bytes themselves is insufficient. Check all supported hashes to
// retain the store's conservative cross-algorithm uniqueness rule.
func equivalentSalt(secret, a, b []byte) bool {
	for _, newHash := range []func() hash.Hash{sha256.New, sha512.New384, sha512.New} {
		left := hmac.New(newHash, a)
		left.Write(secret)
		right := hmac.New(newHash, b)
		right.Write(secret)
		if hmac.Equal(left.Sum(nil), right.Sum(nil)) {
			return true
		}
	}
	return false
}

func (s *OSCORECredentials) Put(tenant, endpoint string, p oscore.Params) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.putLocked(tenant, endpoint, p)
}

func (s *OSCORECredentials) putLocked(tenant, endpoint string, p oscore.Params) (bool, error) {
	key := oscoreKey{tenant, endpoint}
	if bytes.Equal(p.SenderID, p.RecipientID) {
		return false, store.ErrEqualOSCOREIDs
	}
	for other, c := range s.records {
		if other == key {
			continue
		}
		if bytes.Equal(c.Params.RecipientID, p.RecipientID) {
			return false, store.ErrDuplicateOSCORERecipient
		}
		if bytes.Equal(c.Params.MasterSecret, p.MasterSecret) && bytes.Equal(c.Params.IDContext, p.IDContext) && bytes.Equal(c.Params.SenderID, p.SenderID) && equivalentSalt(p.MasterSecret, c.Params.MasterSalt, p.MasterSalt) {
			return false, store.ErrDuplicateOSCORESender
		}
	}
	if s.records == nil {
		s.records = make(map[oscoreKey]store.OSCORECredential)
	}
	_, existed := s.records[key]
	s.records[key] = store.OSCORECredential{Params: cloneOSCORE(p), UpdatedAt: time.Now().UTC()}
	return existed, nil
}

func (s *OSCORECredentials) Delete(tenant, endpoint string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := oscoreKey{tenant, endpoint}
	_, ok := s.records[k]
	delete(s.records, k)
	return ok
}

func (s *OSCORECredentials) All() []store.OSCORECredentialRecord {
	s.mu.RLock()
	defer s.mu.RUnlock()
	result := make([]store.OSCORECredentialRecord, 0, len(s.records))
	for k, c := range s.records {
		c.Params = cloneOSCORE(c.Params)
		result = append(result, store.OSCORECredentialRecord{Tenant: k.tenant, Endpoint: k.endpoint, Credential: c})
	}
	return result
}
