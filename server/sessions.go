package server

import "sync"

// sessions holds the session of every live registration. Several registrations
// can share one. Around a change of the store: begin, then commit or abort. A
// session counts from commit on, so not while the store is slow. A registration
// can end as soon as it is stored, and drop then makes the later commit do
// nothing.
type sessions struct {
	mu    sync.RWMutex
	byReg map[string]Peer // by registration ID; nil between begin and commit
	count map[Peer]int    // registrations per session
}

func (s *sessions) has(p Peer) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.count[p] > 0
}

func (s *sessions) begin(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.byReg == nil {
		s.byReg, s.count = map[string]Peer{}, map[Peer]int{}
	}
	if _, ok := s.byReg[id]; !ok {
		s.byReg[id] = nil
	}
}

// commit makes p the session of the registration, unless it has ended.
func (s *sessions) commit(id string, p Peer) {
	s.mu.Lock()
	var changed []Peer
	if old, ok := s.byReg[id]; ok && old != p {
		s.byReg[id] = p
		if s.count[p]++; s.count[p] == 1 {
			changed = append(changed, p)
		}
		changed = append(changed, s.releaseLocked(old)...)
	}
	s.mu.Unlock()
	notify(changed)
}

// abort ends a begin without a change.
func (s *sessions) abort(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.byReg[id] == nil {
		delete(s.byReg, id)
	}
}

// drop forgets a registration that has ended.
func (s *sessions) drop(id string) {
	s.mu.Lock()
	old := s.byReg[id]
	delete(s.byReg, id)
	changed := s.releaseLocked(old)
	s.mu.Unlock()
	notify(changed)
}

// releaseLocked returns p if this was its last registration.
func (s *sessions) releaseLocked(p Peer) []Peer {
	if p == nil {
		return nil
	}
	if s.count[p]--; s.count[p] > 0 {
		return nil
	}
	delete(s.count, p)
	return []Peer{p}
}

func notify(changed []Peer) {
	for _, p := range changed {
		if r, ok := p.(RegistrationPeer); ok {
			r.RegistrationChanged()
		}
	}
}
