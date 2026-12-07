package server

import (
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
	at := s.cfg.Now()
	entries := uplinkInflight.active[s]
	if entries == nil {
		entries = make(map[*time.Time]struct{})
		uplinkInflight.active[s] = entries
	}
	entries[&at] = struct{}{}
	uplinkInflight.Unlock()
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
	defer uplinkInflight.Unlock()
	var oldest time.Time
	found := false
	for at := range uplinkInflight.active[s] {
		if !found || at.Before(oldest) {
			oldest, found = *at, true
		}
	}
	if !found {
		return s.cfg.Now()
	}
	return oldest
}
