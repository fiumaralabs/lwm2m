package coapudp

import (
	"hash/maphash"
	"log"
	"math/rand/v2"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

// Peer is one address of a device. It has no goroutine.
type Peer struct {
	// Value belongs to the user of the package, see Config.NewPeer.
	Value any

	l       *Listener
	route   route
	source  []byte // route.source()
	backlog backlog
	changes atomic.Uint64 // calls of RegistrationChanged

	prev, next *Peer // in unregistered, and guarded by it
	listed     bool

	mu         sync.Mutex // after the shard's
	sock       *socket    // that it last used
	dedup      dedup
	charged    int // of dedup, in Listener.memory
	replies    int // the part of charged that is for replies
	nextID     uint16
	seen       tick // latest message
	useful     tick // latest request that succeeded, or 0
	busy       int  // messages queued or being handled, with their follow-up actions
	registered bool
	gone       bool // not in the table any more
}

// RemoteAddr returns the device's address.
func (p *Peer) RemoteAddr() *net.UDPAddr { return net.UDPAddrFromAddrPort(p.route.remote) }

// Gone reports whether the peer was dropped. A device that sends again gets a
// new one.
func (p *Peer) Gone() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.gone
}

// settle charges what has changed in p.dedup. The caller holds p.mu.
func (p *Peer) settle() {
	n := p.dedup.size()
	p.l.memory.add(!p.registered, n-p.charged, p.dedup.bytes-p.replies)
	p.charged, p.replies = n, p.dedup.bytes
}

// idle reports whether the idle check may drop p: nothing is queued or running,
// and no message that had an effect can still be repeated. The caller holds
// p.mu.
func (p *Peer) idle(now, limit tick) bool {
	return !p.registered && p.busy == 0 && now.since(p.seen) > int32(limit) &&
		(p.useful == 0 || now.since(p.useful) > int32(lifetime))
}

const shardCount = 64

type shard struct {
	mu sync.Mutex
	m  map[route]*Peer
}

// peers is the table of a listener. Lock order: unregistered, shard, peer,
// queue. None of them is held while calling the core or a socket.
type peers struct {
	shards [shardCount]shard
	seed   maphash.Seed
	unregistered
}

// unregistered limits the peers without a registration (#997), which anyone can
// create with a request from a new or forged address. Longest idle first.
type unregistered struct {
	mu          sync.Mutex
	first, last *Peer
	n, reserved int
	max         int
	logged      time.Time
}

// evictionScan is how many peers one new address looks at, so that it costs
// constant time.
const evictionScan = 16

func (t *peers) shard(r route) *shard {
	return &t.shards[maphash.Comparable(t.seed, r)%shardCount]
}

func (t *peers) get(r route) *Peer {
	s := t.shard(r)
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.m[r]
}

func (t *peers) count() (n int) {
	for i := range t.shards {
		s := &t.shards[i]
		s.mu.Lock()
		n += len(s.m)
		s.mu.Unlock()
	}
	return n
}

// list returns the peers of shard i.
func (t *peers) list(i int) []*Peer {
	s := &t.shards[i]
	s.mu.Lock()
	defer s.mu.Unlock()
	l := make([]*Peer, 0, len(s.m))
	for _, p := range s.m {
		l = append(l, p)
	}
	return l
}

// peer returns the peer at r, a new one if need be, or nil if there is no room.
func (l *Listener) peer(s *socket, r route) *Peer {
	t := &l.peers
	if p := t.get(r); p != nil {
		return p
	}
	if !t.reserve() {
		return nil
	}
	p := &Peer{l: l, route: r, source: r.source(), sock: s, nextID: uint16(rand.Uint32())}
	p.Value = l.cfg.NewPeer(p)
	sh := t.shard(r)
	sh.mu.Lock()
	other := sh.m[r]
	if other == nil {
		sh.m[r] = p
	}
	sh.mu.Unlock()

	t.mu.Lock()
	defer t.mu.Unlock()
	t.reserved--
	if other != nil { // another reader was first
		return other
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.registered && !p.gone {
		t.push(p)
	}
	return p
}

// reserve makes room for a new peer, and reports whether there is.
func (t *peers) reserve() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	full, dropped := t.n+t.reserved >= t.max, false
	for range evictionScan {
		p := t.first
		if p == nil || t.n+t.reserved < t.max {
			break
		}
		if t.dropLocked(p, func() bool { return p.busy == 0 }) {
			dropped = true
		} else {
			t.remove(p)
			t.push(p)
		}
	}
	if now := time.Now(); full && now.Sub(t.logged) >= time.Minute {
		t.logged = now
		log.Printf("coap: %d peers without a registration, the limit: closing idle ones to admit new ones", t.max)
	}
	// More than one can be over the limit, when many registrations end at once.
	if full && !dropped {
		return false
	}
	t.reserved++
	return true
}

// dropLocked removes an unregistered peer if may, called with p.mu held, allows
// it. A message that arrives later gets a new peer, so a Register cannot succeed
// on one that is being dropped. The caller holds t.mu.
func (t *peers) dropLocked(p *Peer, may func() bool) bool {
	s := t.shard(p.route)
	s.mu.Lock()
	defer s.mu.Unlock()
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.gone || p.registered || !may() {
		return false
	}
	p.gone = true
	delete(s.m, p.route)
	p.dedup = dedup{}
	p.settle()
	t.remove(p)
	return true
}

// touch notes that p has sent a message.
func (t *peers) touch(p *Peer) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if p.listed && t.last != p {
		t.remove(p)
		t.push(p)
	}
}

func (u *unregistered) push(p *Peer) {
	if p.listed {
		return
	}
	p.listed, p.prev = true, u.last
	if u.last == nil {
		u.first = p
	} else {
		u.last.next = p
	}
	u.last = p
	u.n++
}

func (u *unregistered) remove(p *Peer) {
	if !p.listed {
		return
	}
	if p.prev == nil {
		u.first = p.next
	} else {
		p.prev.next = p.next
	}
	if p.next == nil {
		u.last = p.prev
	} else {
		p.next.prev = p.prev
	}
	p.listed, p.prev, p.next = false, nil, nil
	u.n--
}

// RegistrationChanged must be called after Config.Registered has changed for p,
// and before the handler of the message that changed it returns. So a peer that
// is not busy has the right state here, and the limit and the idle check need
// not ask.
func (p *Peer) RegistrationChanged() {
	change := p.changes.Add(1)
	registered := p.l.cfg.Registered(p) // no lock held
	t := &p.l.peers
	t.mu.Lock()
	defer t.mu.Unlock()
	if p.changes.Load() != change {
		return // the later call has asked later
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.gone || p.registered == registered {
		return
	}
	p.registered = registered
	p.l.memory.move(!registered, p.charged, p.replies)
	if registered {
		t.remove(p)
	} else {
		t.push(p)
	}
}

// sweep forgets what has expired in shard i, and drops its idle peers.
func (l *Listener) sweep(i int, now tick) {
	for _, p := range l.peers.list(i) {
		p.mu.Lock()
		if !p.gone {
			p.dedup.shrink(now)
			p.settle()
		}
		idle := p.idle(now, l.idle)
		p.mu.Unlock()
		if idle {
			l.peers.mu.Lock()
			l.peers.dropLocked(p, func() bool { return p.idle(now, l.idle) })
			l.peers.mu.Unlock()
		}
	}
}

// reclaim drops stored replies until n bytes fit, and reports whether they do.
// It takes them from one shard at a time, the older half of their ages first,
// and holds no lock of a peer between two peers. Message IDs stay.
func (l *Listener) reclaim(unreg bool, n int, now tick) bool {
	l.reclaiming.Lock()
	defer l.reclaiming.Unlock()
	m := &l.memory
	for range 12 * shardCount { // ages halve 12 times in a lifetime
		onlyUnregistered := false
		switch {
		case m.used[total].Load()+int64(n) > m.max[total]:
			if m.reply[total].Load() <= 0 {
				return false
			}
		case unreg && m.used[unregisteredPart].Load()+int64(n) > m.max[unregisteredPart]:
			if onlyUnregistered = true; m.reply[unregisteredPart].Load() <= 0 {
				return false
			}
		default:
			return true
		}
		list := l.peers.list(l.nextReclaim)
		l.nextReclaim = (l.nextReclaim + 1) % shardCount
		var age int32 = -1
		each := func(f func(*Peer)) {
			for _, p := range list {
				p.mu.Lock()
				if !p.gone && len(p.dedup.replies) > 0 && !(onlyUnregistered && p.registered) {
					f(p)
				}
				p.mu.Unlock()
			}
		}
		each(func(p *Peer) { age = max(age, now.since(p.dedup.replies[0].at), 0) })
		if age < 0 {
			continue
		}
		each(func(p *Peer) {
			p.dedup.dropOldReplies(now - tick(age/2))
			p.settle()
		})
	}
	return false
}
