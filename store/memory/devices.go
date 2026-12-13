// Package memory provides in-memory native API stores.
package memory

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"maps"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store"
)

// Devices stores tenant-isolated metadata. Its zero value is usable.
type Devices struct {
	// CredentialCommitBarrier is optional and must be set before use. It only
	// guards PutCredentialSet and DeleteCredentialSet, not other mutations.
	CredentialCommitBarrier store.CredentialCommitBarrier
	mu                      sync.RWMutex
	records                 map[string]map[string]store.Device
	creates                 map[string]map[string]store.DeviceCreateOutcome
	security                *server.MemorySecurityStore
	dtls                    *DTLSSessions
	oscore                  OSCORECredentials
	generations             map[oscoreKey][16]byte
	deviceSecurityHook      func(string) error
	bootstrapConfigs        map[string]map[string]json.RawMessage
	replayMu                sync.Mutex
	replays                 map[deviceReplayKey]*deviceReplay
	pendingUplinks          map[pendingUplinkKey]time.Time
}

var _ store.Devices = (*Devices)(nil)

func clone(d store.Device) store.Device {
	d.Labels = maps.Clone(d.Labels)
	if d.LastSeenAt != nil {
		at := *d.LastSeenAt
		d.LastSeenAt = &at
	}
	return d
}
func (s *Devices) Create(tenant string, d store.Device) (store.Device, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.createLocked(tenant, d)
}

func (s *Devices) createLocked(tenant string, d store.Device) (store.Device, error) {
	if s.records == nil {
		s.records = map[string]map[string]store.Device{}
	}
	if s.records[tenant] == nil {
		s.records[tenant] = map[string]store.Device{}
	}
	if _, ok := s.records[tenant][d.Endpoint]; ok {
		return store.Device{}, store.ErrDeviceExists
	}
	d.CreatedAt = time.Now().UTC()
	d.UpdatedAt = d.CreatedAt
	d.LastSeenAt = nil
	if d.Labels == nil {
		d.Labels = map[string]string{}
	}
	s.records[tenant][d.Endpoint] = clone(d)
	s.bumpCredentialLocked(tenant, d.Endpoint)
	return clone(d), nil
}
func (s *Devices) Get(tenant, ep string) (store.Device, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	d, ok := s.records[tenant][ep]
	if !ok {
		return d, store.ErrDeviceNotFound
	}
	return clone(d), nil
}
func (s *Devices) SetProfile(tenant, ep, profile string) (store.Device, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.records[tenant][ep]
	if !ok {
		return store.Device{}, store.ErrDeviceNotFound
	}
	d.Profile = profile
	d.UpdatedAt = time.Now().UTC()
	s.records[tenant][ep] = d
	return clone(d), nil
}
func (s *Devices) PatchDevice(tenant, ep string, p store.DevicePatch) (store.Device, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.records[tenant][ep]
	if !ok {
		return store.Device{}, store.ErrDeviceNotFound
	}
	if p.Name != nil {
		d.Name = *p.Name
	}
	if p.Profile != nil {
		d.Profile = *p.Profile
	}
	if p.Labels != nil {
		d.Labels = maps.Clone(*p.Labels)
	}
	d.UpdatedAt = time.Now().UTC()
	s.records[tenant][ep] = d
	return clone(d), nil
}
func (s *Devices) Delete(tenant, ep string) error {
	if s.CredentialCommitBarrier != nil {
		s.CredentialCommitBarrier.Lock()
		defer s.CredentialCommitBarrier.Unlock()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.records[tenant][ep]; !ok {
		return store.ErrDeviceNotFound
	}
	if _, exists := s.securityLocked().ByEndpoint(ep); exists {
		for owner, records := range s.records {
			if _, duplicate := records[ep]; owner != tenant && duplicate {
				return errors.New("memory: ambiguous security credential owner")
			}
		}
	}
	old, hadSecurity, err := s.securityLocked().Remove(ep)
	if err != nil {
		return err
	}
	if hadSecurity {
		s.revokeDTLSLocked(old)
	}
	delete(s.records[tenant], ep)
	delete(s.generations, oscoreKey{tenant, ep})
	s.oscore.Delete(tenant, ep)
	return nil
}
func (s *Devices) Seen(tenant, ep string, at time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.records[tenant][ep]
	if ok && (d.LastSeenAt == nil || at.After(*d.LastSeenAt)) {
		at = at.UTC()
		d.LastSeenAt = &at
		s.records[tenant][ep] = d
	}
}

type deviceCursor struct {
	Tenant, Q, Status *string
	After             string
}

func (s *Devices) List(tenant string, f store.DeviceFilter, cursor string, limit int) ([]store.Device, string, error) {
	c := deviceCursor{Tenant: &tenant, Q: &f.Q, Status: &f.Status}
	if cursor != "" {
		c = deviceCursor{}
		b, err := base64.RawURLEncoding.DecodeString(cursor)
		if err != nil || json.Unmarshal(b, &c) != nil || c.Tenant == nil || c.Q == nil || c.Status == nil || *c.Tenant != tenant || *c.Q != f.Q || *c.Status != f.Status || c.After == "" {
			return nil, "", store.ErrDeviceCursor
		}
	}
	if limit < 1 || limit > 500 {
		return nil, "", store.ErrDeviceCursor
	}
	s.mu.RLock()
	items := make([]store.Device, 0, len(s.records[tenant]))
	for _, d := range s.records[tenant] {
		items = append(items, clone(d))
	}
	s.mu.RUnlock()
	sort.Slice(items, func(i, j int) bool { return items[i].Endpoint < items[j].Endpoint })
	out := make([]store.Device, 0)
	next := ""
	for _, d := range items {
		if d.Endpoint <= c.After || (!strings.Contains(d.Endpoint, f.Q) && !strings.Contains(d.Name, f.Q)) || (f.Status != "" && (f.StatusOf == nil || f.StatusOf(d) != f.Status)) {
			continue
		}
		if len(out) == limit {
			c.After = out[len(out)-1].Endpoint
			b, _ := json.Marshal(c)
			next = base64.RawURLEncoding.EncodeToString(b)
			break
		}
		out = append(out, d)
	}
	return out, next, nil
}

// WithDeviceSnapshot holds the device read lock until fn completes.
func (s *Devices) WithDeviceSnapshot(tenant string, fn func([]store.Device) error) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	devices := make([]store.Device, 0, len(s.records[tenant]))
	for _, d := range s.records[tenant] {
		devices = append(devices, clone(d))
	}
	return fn(devices)
}
