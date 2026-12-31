package server

import (
	"container/list"
	"encoding/binary"
	"fmt"
	"math/rand/v2"
	"testing"
	"time"
)

func replayKey(i int) (key [32]byte) {
	binary.BigEndian.PutUint64(key[:], uint64(i))
	return key
}

func TestReplayCacheExpiry(t *testing.T) {
	var c replayCache
	start := time.Now()
	reg := &Registration{ID: "r"}
	c.put(replayKey(1), reg, start)
	c.put(replayKey(2), reg, start.Add(time.Second))

	c.prune(start.Add(replayLifetime-1), replayLifetime)
	if entry, ok := c.get(replayKey(1)); !ok || entry.registration != reg {
		t.Fatal("entry dropped inside its window")
	}
	c.prune(start.Add(replayLifetime), replayLifetime)
	if _, ok := c.get(replayKey(1)); ok {
		t.Fatal("expired entry kept")
	}
	if _, ok := c.get(replayKey(2)); !ok {
		t.Fatal("live entry dropped with an expired one")
	}
}

func TestReplayCacheRefreshRestartsWindow(t *testing.T) {
	var c replayCache
	start := time.Now()
	refreshed := &Registration{ID: "new"}
	c.put(replayKey(1), &Registration{ID: "old"}, start)
	c.put(replayKey(2), refreshed, start.Add(time.Second))
	c.put(replayKey(1), refreshed, start.Add(2*time.Second))

	c.prune(start.Add(replayLifetime+time.Second), replayLifetime)
	if entry, ok := c.get(replayKey(1)); !ok || entry.registration != refreshed {
		t.Fatal("refreshed entry expired at its first deadline")
	}
	if _, ok := c.get(replayKey(2)); ok {
		t.Fatal("expired entry kept behind a refreshed one")
	}
	c.prune(start.Add(replayLifetime+2*time.Second), replayLifetime)
	if len(c.entries) != 0 || c.order.Len() != 0 {
		t.Fatal("refreshed entry outlived its second deadline")
	}
}

// scanReplays is the full-scan cache that replayCache replaced.
type scanReplays map[[32]byte]time.Time

func (m scanReplays) prune(now time.Time) (oldest [32]byte) {
	var at time.Time
	for key, t := range m {
		if !now.Before(t.Add(replayLifetime)) {
			delete(m, key)
		} else if at.IsZero() || t.Before(at) {
			at, oldest = t, key
		}
	}
	return oldest
}

// Expiry and capacity eviction must keep exactly the entries the full scan kept.
func TestReplayCacheMatchesFullScan(t *testing.T) {
	rng := rand.New(rand.NewPCG(973, 0))
	var c replayCache
	want := scanReplays{}
	now := time.Now()
	evicted, expired := 0, 0
	for step := range 20_000 {
		// Alternate between filling to capacity and letting entries expire.
		gap := 100 * time.Millisecond
		if step/4000%2 == 1 {
			gap = time.Second
		}
		now = now.Add(1 + time.Duration(rng.Int64N(int64(gap))))
		key := replayKey(rng.IntN(2 * replayLimit))
		if rng.IntN(10) == 0 {
			c.remove(key)
			delete(want, key)
		} else {
			before := len(want)
			oldest := want.prune(now)
			expired += before - len(want)
			if len(want) >= replayLimit {
				delete(want, oldest)
				evicted++
			}
			want[key] = now
			c.prune(now, replayLifetime)
			c.put(key, nil, now)
		}
		if len(c.entries) != len(want) || c.order.Len() != len(want) {
			t.Fatalf("step %d: %d entries, %d ordered, want %d", step, len(c.entries), c.order.Len(), len(want))
		}
		if step%50 != 0 {
			continue // the size is checked every step, the contents often enough
		}
		for key, at := range want {
			if entry, ok := c.get(key); !ok || !entry.at.Equal(at) {
				t.Fatalf("step %d: entry %x = %v %v, want %v", step, key[:8], entry.at, ok, at)
			}
		}
	}
	if evicted == 0 || expired == 0 {
		t.Fatalf("not exercised: %d evicted, %d expired", evicted, expired)
	}
}

func TestServerReplayRememberPrunesExpired(t *testing.T) {
	s := New(Config{})
	defer s.Close()
	reg := &Registration{ID: "r", Endpoint: "node", Lifetime: time.Hour, LastUpdate: time.Now()}
	s.store.Add(reg)
	s.replayMu.Lock()
	s.replays.put(replayKey(1), reg, time.Now().Add(-replayLifetime))
	s.replayMu.Unlock()
	s.replayRemember(replayKey(2), reg)

	s.replayMu.Lock()
	_, ok := s.replays.get(replayKey(1))
	s.replayMu.Unlock()
	if ok {
		t.Fatal("expired exchange kept")
	}
	if got, err := s.replayLookup(replayKey(2), reg.Identity); err != nil || got == nil || got.ID != reg.ID {
		t.Fatalf("exchange inside its window not recognised: %+v, %v", got, err)
	}
}

// BenchmarkReplayPrune measures remembering one exchange with n live entries.
// Sizes above replayLimit don't occur in production; they show the scaling.
func BenchmarkReplayPrune(b *testing.B) {
	for _, n := range []int{1000, 100_000} {
		fill := func(c *replayCache) {
			c.entries = make(map[[32]byte]*list.Element)
			now := time.Now()
			for i := range n {
				key := replayKey(i)
				c.entries[key] = c.order.PushBack(replayEntry{key: key, at: now})
			}
		}
		b.Run(fmt.Sprintf("server/entries=%d", n), func(b *testing.B) {
			s := &Server{}
			fill(&s.replays)
			reg := &Registration{ID: "r"}
			b.ReportAllocs()
			b.ResetTimer()
			for i := range b.N {
				s.replayRemember(replayKey(n+i), reg)
			}
			b.StopTimer()
			s.replayTimer.Stop()
		})
		b.Run(fmt.Sprintf("store/entries=%d", n), func(b *testing.B) {
			s := NewMemoryStore()
			fill(&s.replays)
			reg := &Registration{ID: "r", Endpoint: "node"}
			b.ReportAllocs()
			b.ResetTimer()
			for i := range b.N {
				key := replayKey(n + i)
				_, _, _, _ = s.AddCheckedReplay(RegisterContext{Exchange: &key}, reg)
			}
			b.StopTimer()
			s.replayTimer.Stop()
		})
	}
}
