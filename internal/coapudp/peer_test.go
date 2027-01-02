package coapudp

import (
	"fmt"
	"math/rand/v2"
	"net/netip"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// table is a listener of which only the peers are used. A test registers a peer
// with set.
type table struct {
	*Listener
	t  *testing.T
	mu sync.Mutex
	r  map[*Peer]bool
}

func newTable(t *testing.T, limit int, memory [2]int64) *table {
	tb := &table{t: t, r: map[*Peer]bool{}}
	tb.Listener = newListener(Config{MaxUnregistered: limit, Idle: 30 * time.Second, memory: memory,
		NewPeer: func(*Peer) any { return nil },
		Registered: func(p *Peer) bool {
			tb.mu.Lock()
			defer tb.mu.Unlock()
			return tb.r[p]
		}})
	return tb
}

func (tb *table) set(p *Peer, registered bool) {
	tb.mu.Lock()
	tb.r[p] = registered
	tb.mu.Unlock()
	p.RegistrationChanged()
}

// message has p handle a message with a reply of n bytes, or not finish it.
func (tb *table) message(p *Peer, mid uint16, n int) {
	p.mu.Lock()
	now := tb.tick(time.Now())
	p.dedup.start(mid, false, now)
	p.busy++
	if n >= 0 {
		p.dedup.finish(mid, make([]byte, n))
		p.busy--
	}
	p.settle()
	p.seen = now
	p.mu.Unlock()
	tb.peers.touch(p)
}

// kept returns which of the addresses 0 to n-1 have a peer.
func (tb *table) kept(n int) (l []int) {
	for i := range n {
		if tb.peers.get(at(i)) != nil {
			l = append(l, i)
		}
	}
	return l
}

func (tb *table) want(what string, n int, want ...int) {
	tb.t.Helper()
	if got := tb.kept(n); !slices.Equal(got, want) {
		tb.t.Errorf("%s: peers %v, want %v", what, got, want)
	}
}

func at(i int) route {
	return route{remote: netip.AddrPortFrom(netip.AddrFrom4([4]byte{10, byte(i >> 16), byte(i >> 8), byte(i)}), 5683)}
}

func (l *Listener) sweepAll() {
	for i := range shardCount {
		l.sweep(i, l.tick(l.cfg.now()))
	}
}

// consistent compares the counters with the peers in the table, when nothing
// is being handled.
func (l *Listener) consistent(t *testing.T) {
	t.Helper()
	var used, replies [2]int64
	listed := 0
	for i := range shardCount {
		for _, p := range l.peers.list(i) {
			p.mu.Lock()
			n, b := int64(p.dedup.size()), int64(p.dedup.bytes)
			used[total] += n
			replies[total] += b
			if !p.registered {
				listed++
				used[unregisteredPart] += n
				replies[unregisteredPart] += b
			}
			if p.listed == p.registered || p.busy != 0 {
				t.Errorf("peer %v: listed %v, registered %v, busy %d", p.route.remote, p.listed, p.registered, p.busy)
			}
			p.mu.Unlock()
		}
	}
	if l.peers.n != listed || l.peers.reserved != 0 {
		t.Errorf("%d unregistered peers and %d reserved, counted %d", l.peers.n, l.peers.reserved, listed)
	}
	for i := range used {
		if g, h := l.memory.used[i].Load(), l.memory.reply[i].Load(); g != used[i] || h != replies[i] {
			t.Errorf("memory part %d: %d used and %d for replies, want %d and %d", i, g, h, used[i], replies[i])
		}
	}
}

// The limit drops the longest silent peer that has no registration and is not
// busy. Without one there is no room.
func TestPeersLimit(t *testing.T) {
	tb := newTable(t, 3, [2]int64{})
	var p [8]*Peer
	for i := range 4 {
		p[i] = tb.peer(nil, at(i))
		if i == 0 {
			tb.set(p[0], true)
		}
	}
	if tb.peer(nil, at(1)) != p[1] {
		t.Error("a known address got a new peer")
	}
	tb.message(p[1], 1, 0)  // 2 is now silent for longest
	tb.message(p[2], 1, -1) // but busy, and last
	tb.peer(nil, at(4))
	tb.want("3 was the longest silent", 5, 0, 1, 2, 4)
	tb.message(p[1], 2, -1)
	tb.message(tb.peers.get(at(4)), 1, -1)
	if tb.peer(nil, at(5)) != nil {
		t.Error("a new peer with all others busy")
	}
	p[1].mu.Lock()
	p[1].busy = 0
	p[1].mu.Unlock()
	if tb.peer(nil, at(5)) == nil {
		t.Error("no room although one is not busy")
	}
	tb.want("1 was no longer busy", 6, 0, 2, 4, 5)
	if !p[1].Gone() || p[0].Gone() {
		t.Error("Gone is wrong")
	}
	tb.set(p[0], false)
	if tb.peer(nil, at(6)) == nil {
		t.Error("no room although a registration ended")
	}
	if n := tb.Peers(); n > 4 {
		t.Errorf("%d peers", n)
	}
}

// One new address looks at a constant number of peers.
func TestPeersLimitScan(t *testing.T) {
	tb := newTable(t, 2*evictionScan, [2]int64{})
	for i := range 2 * evictionScan {
		p := tb.peer(nil, at(i))
		if i < evictionScan {
			tb.message(p, 1, -1)
		}
	}
	for i := range evictionScan { // the busy ones to the front
		tb.message(tb.peers.get(at(evictionScan+i)), 1, 0)
	}
	if tb.peer(nil, at(1000)) != nil {
		t.Error("looked further than it should")
	}
	if tb.peer(nil, at(1000)) == nil {
		t.Error("the busy ones were not moved out of the way")
	}
}

func TestPeersIdle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tb := newTable(t, 100, [2]int64{})
		for i := range 4 {
			tb.message(tb.peer(nil, at(i)), 1, 10)
		}
		tb.set(tb.peers.get(at(0)), true)
		useful := tb.peers.get(at(1))
		useful.useful = useful.seen
		tb.peers.get(at(2)).busy++
		time.Sleep(29 * time.Second)
		tb.sweepAll()
		tb.want("before the idle time", 4, 0, 1, 2, 3)
		time.Sleep(2 * time.Second)
		tb.sweepAll()
		tb.want("after the idle time", 4, 0, 1, 2)
		time.Sleep(217 * time.Second) // 248 s: the lifetime
		tb.sweepAll()
		tb.want("after the lifetime", 4, 0, 2)
		tb.peers.get(at(2)).busy--
		tb.sweepAll()
		tb.want("no longer busy", 4, 0)
		tb.consistent(t)
		if n := tb.memory.used[total].Load(); n != 0 {
			t.Errorf("%d bytes for a peer whose messages have expired", n)
		}
	})
}

// Reclaiming drops old replies before new ones, and those of registered peers
// only when the total is short. IDs stay.
func TestPeersReclaim(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tb := newTable(t, 100, [2]int64{200_000, 100_000})
		const n = 20
		for i := range n {
			tb.message(tb.peer(nil, at(i)), 1, 1000)
			if i%2 == 0 {
				tb.set(tb.peers.get(at(i)), true)
			}
		}
		time.Sleep(100 * time.Second)
		for i := range n {
			tb.message(tb.peers.get(at(i)), 2, 1000)
		}
		replies := func(registered bool, mid uint16) (found int) {
			for i := range n {
				p := tb.peers.get(at(i))
				s, _, b := p.dedup.find(mid, tb.tick(time.Now()))
				if s != finished {
					t.Errorf("peer %d has forgotten message %d", i, mid)
				}
				if b != nil && p.registered == registered {
					found++
				}
			}
			return found
		}
		now := tb.tick(time.Now())
		// Half of the old replies of the unregistered ones.
		free := 100_000 - int(tb.memory.used[unregisteredPart].Load())
		if !tb.reclaim(true, free+5000, now) {
			t.Error("unregistered: does not fit")
		}
		if o, nw, reg := replies(false, 1), replies(false, 2), replies(true, 1); o > 5 || nw != n/2 || reg != n/2 {
			t.Errorf("unregistered: %d old and %d new replies left, and %d old ones of registered peers", o, nw, reg)
		}
		free = 200_000 - int(tb.memory.used[total].Load())
		if !tb.reclaim(false, free+10_000, now) {
			t.Error("total: does not fit")
		}
		for i := range shardCount { // the order is per shard
			oldLeft, newGone := false, false
			for _, p := range tb.peers.list(i) {
				_, _, first := p.dedup.find(1, now)
				_, _, second := p.dedup.find(2, now)
				oldLeft, newGone = oldLeft || first != nil, newGone || second == nil
			}
			if oldLeft && newGone {
				t.Errorf("total: shard %d lost a new reply before an old one", i)
			}
		}
		if tb.reclaim(false, 200_000, now) {
			t.Error("the IDs alone do not leave that much")
		}
		if l := replies(false, 2) + replies(true, 2); l != 0 {
			t.Errorf("%d replies left when nothing else helped", l)
		}
		tb.consistent(t)
	})
}

// Everything at once, for the race detector and the counters.
func TestPeersConcurrent(t *testing.T) {
	tb := newTable(t, 50, [2]int64{60_000, 30_000})
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Go(func() {
			r := rand.New(rand.NewPCG(1, uint64(g)))
			for range 3000 {
				switch r.IntN(20) {
				case 0:
					tb.sweep(r.IntN(shardCount), tb.tick(time.Now().Add(time.Duration(r.IntN(300))*time.Second)))
				case 1:
					tb.reclaim(r.IntN(2) == 0, r.IntN(20_000), tb.tick(time.Now()))
				default:
					p := tb.peer(nil, at(r.IntN(200)))
					if p == nil {
						continue
					}
					p.mu.Lock()
					gone := p.gone
					if !gone {
						p.busy++
					}
					p.mu.Unlock()
					if gone {
						continue
					}
					if r.IntN(3) == 0 {
						tb.set(p, r.IntN(2) == 0)
					}
					p.mu.Lock()
					mid := uint16(r.IntN(1 << 16))
					if s, _, _ := p.dedup.find(mid, tb.tick(time.Now())); s == unseen {
						p.dedup.start(mid, false, tb.tick(time.Now()))
						p.dedup.finish(mid, make([]byte, r.IntN(200)))
					}
					p.settle()
					p.busy--
					p.mu.Unlock()
					tb.peers.touch(p)
				}
			}
		})
	}
	wg.Wait()
	tb.consistent(t)
	if n := tb.peers.n; n > 50+8 {
		t.Error(fmt.Sprint(n, " unregistered peers, the limit is 50"))
	}
}
