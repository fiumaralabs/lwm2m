package memory

import (
	"context"
	"time"
)

type pendingUplinkKey struct{ tenant, endpoint, exchange string }

// PendingUplink records the first acceptance of a live exchange before its effect.
func (s *Devices) PendingUplink(ctx context.Context, tenant, endpoint, exchange string, at time.Time) (time.Time, error) {
	if err := ctx.Err(); err != nil {
		return time.Time{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return time.Time{}, err
	}
	if s.pendingUplinks == nil {
		s.pendingUplinks = make(map[pendingUplinkKey]time.Time)
	}
	for k, accepted := range s.pendingUplinks {
		if !accepted.After(at.Add(-247 * time.Second)) {
			delete(s.pendingUplinks, k)
		}
	}
	k := pendingUplinkKey{tenant, endpoint, exchange}
	if accepted, ok := s.pendingUplinks[k]; ok {
		return accepted, nil
	}
	at = time.Unix(0, at.UnixNano())
	s.pendingUplinks[k] = at
	return at, nil
}

// LookupPendingUplink finds a still-live exchange without creating one.
func (s *Devices) LookupPendingUplink(ctx context.Context, tenant, endpoint, exchange string, at time.Time) (time.Time, bool, error) {
	if err := ctx.Err(); err != nil {
		return time.Time{}, false, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if err := ctx.Err(); err != nil {
		return time.Time{}, false, err
	}
	accepted, ok := s.pendingUplinks[pendingUplinkKey{tenant, endpoint, exchange}]
	if !ok || !accepted.After(at.Add(-247*time.Second)) {
		return time.Time{}, false, nil
	}
	return accepted, true, nil
}

// CompletePendingUplink removes only the matching accepted instance.
func (s *Devices) CompletePendingUplink(ctx context.Context, tenant, endpoint, exchange string, accepted time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	k := pendingUplinkKey{tenant, endpoint, exchange}
	if current, ok := s.pendingUplinks[k]; ok && current.Equal(accepted) {
		delete(s.pendingUplinks, k)
	}
	return nil
}
