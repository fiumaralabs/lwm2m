package server

import (
	"log"
	"sync"
	"time"
)

// Active uplinks are kept only until their handlers return. The shared lock
// makes taking a timestamp and registering it atomic with reading the watermark.
var uplinkInflight = struct {
	sync.Mutex
	active map[*Server]map[*time.Time]struct{}
}{active: make(map[*Server]map[*time.Time]struct{})}

func (s *Server) beginUplink() (time.Time, func()) {
	uplinkInflight.Lock()
	at, steppedBack := s.uplinkNowLocked()
	entries := uplinkInflight.active[s]
	if entries == nil {
		entries = make(map[*time.Time]struct{})
		uplinkInflight.active[s] = entries
	}
	entries[&at] = struct{}{}
	uplinkInflight.Unlock()
	if steppedBack {
		log.Print("uplink receipt clock moved backwards; clamping timestamps")
	}
	return at, func() {
		uplinkInflight.Lock()
		delete(entries, &at)
		if len(entries) == 0 {
			delete(uplinkInflight.active, s)
		}
		uplinkInflight.Unlock()
	}
}

// LowWatermark returns the oldest in-flight uplink timestamp, or the current
// server clock if none are in flight. It is not a durable coverage watermark.
func (s *Server) LowWatermark() time.Time {
	uplinkInflight.Lock()
	var oldest time.Time
	found := false
	for at := range uplinkInflight.active[s] {
		if !found || at.Before(oldest) {
			oldest, found = *at, true
		}
	}
	if !found {
		at, steppedBack := s.uplinkNowLocked()
		uplinkInflight.Unlock()
		if steppedBack {
			log.Print("uplink receipt clock moved backwards; clamping timestamps")
		}
		return at
	}
	uplinkInflight.Unlock()
	return oldest
}

// uplinkNowLocked advances the shared receipt and idle-watermark clock.
func (s *Server) uplinkNowLocked() (time.Time, bool) {
	// Receipts are persisted as wall time; do not compare monotonic readings.
	now := s.cfg.Now().Round(0)
	if reserve, ok := s.store.(interface {
		ReserveUplinkTime(time.Time) (time.Time, error)
	}); ok {
		candidate := now
		if candidate.Before(s.uplinkClock) {
			candidate = s.uplinkClock
		}
		if candidate.After(s.uplinkReserved) {
			bound, err := reserve.ReserveUplinkTime(candidate.Add(s.cfg.UplinkReserveWindow))
			if err != nil {
				log.Printf("uplink receipt reservation failed; capping timestamps: %v", err)
			} else {
				s.uplinkReserved = bound.Round(0)
			}
		}
		// Without a seeded run there is no durable bound to cap against.
		// Preserve legacy fail-open behavior for stores used without a run.
		if !s.uplinkReserved.IsZero() && now.After(s.uplinkReserved) {
			now = s.uplinkReserved
		}
	}
	if now.Before(s.uplinkClock) {
		first := !s.uplinkClockBehind
		s.uplinkClockBehind = true
		return s.uplinkClock, first
	}
	s.uplinkClock = now
	s.uplinkClockBehind = false
	return now, false
}
