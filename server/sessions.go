package server

import "sync"

// sessions holds the session of every live registration. Several registrations
// can share one. A registration is set before it is stored, because it can
// expire as soon as it is, and dropped when it ends.
type sessions struct {
	mu    sync.RWMutex
	byReg map[string]Peer // by registration ID
	count map[Peer]int    // registrations per session
}

func (s *sessions) has(p Peer) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.count[p] > 0
}

// set makes p the session of a registration and returns the one it had.
func (s *sessions) set(id string, p Peer) (old Peer) {
	s.mu.Lock()
	old = s.byReg[id]
	changed := s.replaceLocked(id, p)
	s.mu.Unlock()
	notify(changed)
	return old
}

// undo puts back what set(id, p) replaced, unless the registration has ended.
func (s *sessions) undo(id string, p, old Peer) {
	s.mu.Lock()
	var changed []Peer
	if s.byReg[id] == p {
		changed = s.replaceLocked(id, old)
	}
	s.mu.Unlock()
	notify(changed)
}

func (s *sessions) drop(id string) { s.set(id, nil) }

// replaceLocked returns the sessions for which has changed.
func (s *sessions) replaceLocked(id string, p Peer) (changed []Peer) {
	old := s.byReg[id]
	if old == p {
		return nil
	}
	if s.byReg == nil {
		s.byReg, s.count = map[string]Peer{}, map[Peer]int{}
	}
	delete(s.byReg, id)
	if p != nil {
		s.byReg[id] = p
		if s.count[p]++; s.count[p] == 1 {
			changed = append(changed, p)
		}
	}
	if old != nil {
		if s.count[old]--; s.count[old] == 0 {
			delete(s.count, old)
			changed = append(changed, old)
		}
	}
	return changed
}

func notify(changed []Peer) {
	for _, p := range changed {
		if r, ok := p.(RegistrationPeer); ok {
			r.RegistrationChanged()
		}
	}
}
