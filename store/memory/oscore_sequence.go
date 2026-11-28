package memory

import (
	"github.com/fiumaralabs/lwm2m/security/oscore"
	"sync"
)

// OSCORESequences reserves ranges in memory. It does not survive a restart.
type OSCORESequences struct {
	mu   sync.Mutex
	high map[[32]byte]uint64
}

func (s *OSCORESequences) ReserveSequence(key [32]byte, count uint64) (uint64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.high == nil {
		s.high = make(map[[32]byte]uint64)
	}
	start := s.high[key]
	if count == 0 || start > oscore.MaxSequence || count > oscore.MaxSequence+1-start {
		return 0, oscore.ErrSequence
	}
	s.high[key] = start + count
	return start, nil
}
