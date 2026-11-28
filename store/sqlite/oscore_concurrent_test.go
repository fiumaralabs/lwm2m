package sqlite_test

import (
	"path/filepath"
	"sync"
	"testing"

	"github.com/fiumaralabs/lwm2m/store/sqlite"
)

func TestOSCORESequencesConcurrentConnections(t *testing.T) {
	path := filepath.Join(t.TempDir(), "shared.db")
	a, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	b, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	var wg sync.WaitGroup
	starts := make(chan uint64, 100)
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			s := a
			if i%2 != 0 {
				s = b
			}
			n, err := s.ReserveSequence([32]byte{5}, 3)
			if err != nil {
				t.Error(err)
				return
			}
			starts <- n
		}(i)
	}
	wg.Wait()
	close(starts)
	seen := map[uint64]bool{}
	for n := range starts {
		if seen[n] || n%3 != 0 || n >= 300 {
			t.Errorf("invalid range start %d", n)
		}
		seen[n] = true
	}
	if len(seen) != 100 {
		t.Fatalf("got %d reservations", len(seen))
	}
}
