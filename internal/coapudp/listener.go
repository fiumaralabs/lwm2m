package coapudp

import (
	"hash/maphash"
	"sync"
	"time"
)

// Config connects a Listener to what it serves. All functions are required and
// are called concurrently.
type Config struct {
	// MaxUnregistered is how many peers without a registration are kept.
	MaxUnregistered int
	// Idle is how long a peer without a registration may stay silent.
	Idle time.Duration

	// NewPeer returns the Value of a new peer.
	NewPeer func(*Peer) any
	// Registered reports whether p has a registration. Peer.RegistrationChanged
	// tells when that changes.
	Registered func(p *Peer) bool

	// For tests. Zero values select the defaults.
	memory [2]int64
	now    func() time.Time
}

const (
	maxMemory             = 256 << 20
	maxMemoryUnregistered = 64 << 20
)

// Listener serves CoAP over plain UDP on one address. So far it has only the
// table of peers.
type Listener struct {
	cfg   Config
	idle  tick
	start time.Time

	peers  peers
	memory memory

	reclaiming  sync.Mutex
	nextReclaim int // shard
}

func newListener(cfg Config) *Listener {
	if cfg.memory == [2]int64{} {
		cfg.memory = [2]int64{maxMemory, maxMemoryUnregistered}
	}
	if cfg.now == nil {
		cfg.now = time.Now
	}
	l := &Listener{cfg: cfg, idle: max(1, tick(cfg.Idle/tickLength)), start: cfg.now(), memory: memory{max: cfg.memory}}
	l.peers.seed, l.peers.max = maphash.MakeSeed(), cfg.MaxUnregistered
	for i := range l.peers.shards {
		l.peers.shards[i].m = map[route]*Peer{}
	}
	return l
}

// Peers returns how many addresses the listener keeps state for.
func (l *Listener) Peers() int { return l.peers.count() }

// tick is the time t. It does not start at 0, which means never in Peer.useful.
func (l *Listener) tick(t time.Time) tick { return 10*lifetime + tick(t.Sub(l.start)/tickLength) }

// received is a message, which is to follow.
type received struct{}

// release gives back the buffers of t, which is not used after it.
func (t *task) release() {}
