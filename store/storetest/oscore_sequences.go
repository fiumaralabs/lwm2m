package storetest

import (
	"errors"
	"sync"
	"testing"

	"github.com/fiumaralabs/lwm2m/security/oscore"
)

// OSCORESequences checks durable range allocation semantics shared by stores.
func OSCORESequences(t *testing.T, newStore func(*testing.T) oscore.SequenceStore) {
	t.Helper()
	s := newStore(t)
	key := [32]byte{1}
	var wg sync.WaitGroup
	starts := make(chan uint64, 100)
	for range 100 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			n, err := s.ReserveSequence(key, 7)
			if err != nil {
				t.Error(err)
				return
			}
			starts <- n
		}()
	}
	wg.Wait()
	close(starts)
	seen := make(map[uint64]bool)
	for n := range starts {
		if n%7 != 0 || n >= 700 || seen[n] {
			t.Errorf("overlapping or invalid start %d", n)
		}
		seen[n] = true
	}
	if len(seen) != 100 {
		t.Fatalf("got %d reservations", len(seen))
	}
	if n, err := s.ReserveSequence([32]byte{2}, 1); err != nil || n != 0 {
		t.Fatalf("independent key: %d %v", n, err)
	}
	if _, err := s.ReserveSequence(key, 0); !errors.Is(err, oscore.ErrSequence) {
		t.Fatalf("zero count: %v", err)
	}
	if _, err := s.ReserveSequence([32]byte{3}, oscore.MaxSequence+1); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReserveSequence([32]byte{3}, 1); !errors.Is(err, oscore.ErrSequence) {
		t.Fatalf("exhaustion: %v", err)
	}
}
