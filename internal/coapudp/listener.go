package coapudp

import (
	"encoding/binary"
	"errors"
	"hash/maphash"
	"sync"
	"time"

	"github.com/plgd-dev/go-coap/v3/message"
	"github.com/plgd-dev/go-coap/v3/message/codes"
	"github.com/plgd-dev/go-coap/v3/udp/coder"
)

// Config connects a Listener to what it serves. All functions are required and
// are called concurrently.
type Config struct {
	// MaxUnregistered is how many peers without a registration are kept.
	MaxUnregistered int
	// Registers is how many Registers are handled at the same time.
	Registers int
	// Idle is how long a peer without a registration may stay silent.
	Idle time.Duration

	// NewPeer returns the Value of a new peer.
	NewPeer func(*Peer) any
	// Registered reports whether p has a registration. Peer.RegistrationChanged
	// tells when that changes.
	Registered func(p *Peer) bool
	// Classify reports whether request m is a Register, and the name it needs a
	// line for, if any. It must not block.
	Classify func(m *message.Message) (register bool, name string)
	// Serve handles a request. It returns the code, options and payload of the
	// reply, and what to do after that was sent. m is not valid after Serve
	// returns. Serve may block.
	Serve func(p *Peer, m *message.Message, arrived time.Time) (reply message.Message, after func())
	// Duplicate is called for every repeated CON, and Refused for every message
	// that is dropped for lack of room.
	Duplicate func()
	Refused   func(reason string)

	// For tests. Zero values select the defaults.
	queue  limits
	memory [2]int64
	now    func() time.Time
}

const (
	maxMemory             = 256 << 20
	maxMemoryUnregistered = 64 << 20
)

// Listener serves CoAP over plain UDP on one address. So far it has no sockets.
type Listener struct {
	cfg   Config
	idle  tick
	start time.Time
	send  func(*socket, []byte, route, []byte) error

	peers  peers
	queue  queue
	memory memory

	reclaiming  sync.Mutex
	nextReclaim int // shard
}

func newListener(cfg Config) *Listener {
	if cfg.queue == (limits{}) {
		cfg.queue = defaultLimits(cfg.Registers)
	}
	if cfg.memory == [2]int64{} {
		cfg.memory = [2]int64{maxMemory, maxMemoryUnregistered}
	}
	if cfg.now == nil {
		cfg.now = time.Now
	}
	l := &Listener{cfg: cfg, idle: max(1, tick(cfg.Idle/tickLength)), start: cfg.now(),
		send: (*socket).write, memory: memory{max: cfg.memory}}
	l.queue = queue{limits: cfg.queue, run: l.serve, lines: map[lineKey]*line{}}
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

// request queues a request, or answers a copy of an earlier one.
func (l *Listener) request(s *socket, t *task, r route) {
	t.arrived = l.cfg.now()
	now, mid := l.tick(t.arrived), uint16(t.msg.MessageID)
	register, name := l.cfg.Classify(&t.msg)
	refuse := func(why refusal) {
		t.release()
		if why != isClosed {
			l.cfg.Refused(string(why))
		}
	}
	for reclaimed := false; ; {
		p := l.peer(s, r)
		if p == nil {
			refuse(peersFull)
			return
		}
		p.mu.Lock()
		if p.gone {
			p.mu.Unlock()
			continue
		}
		state, _, again := p.dedup.find(mid, now)
		if state != unseen {
			p.settle()
			p.sock, p.seen = s, now
			p.mu.Unlock()
			l.duplicate(p, s, t, state, again)
			return
		}
		need := p.dedup.growth(now)
		p.settle()
		unreg := !p.registered
		if need > 0 && !l.memory.take(unreg, need) {
			p.mu.Unlock()
			if reclaimed || !l.reclaim(unreg, need, now) {
				refuse(memoryFull)
				return
			}
			reclaimed = true
			continue
		}
		t.peer, t.class = p, established
		switch {
		case register:
			t.class = admission
		case unreg:
			t.class = fresh
		}
		if why := l.queue.add(t, name); why != queuedOK {
			l.memory.add(unreg, -need, 0)
			p.mu.Unlock()
			refuse(why)
			return
		}
		// t may be with a worker already, but that needs p.mu to finish it.
		p.dedup.start(mid, false, now)
		p.charged += need
		p.settle()
		p.busy++
		p.sock, p.seen = s, now
		p.mu.Unlock()
		if unreg {
			l.peers.touch(p)
		}
		return
	}
}

// duplicate repeats the reply, if there is one. An Empty ACK instead would
// promise a response that never comes.
func (l *Listener) duplicate(p *Peer, s *socket, t *task, state state, again []byte) {
	con := t.msg.Type == message.Confirmable
	t.release()
	if con {
		l.cfg.Duplicate()
	}
	switch {
	case again != nil:
		_ = l.send(s, again, p.route, p.source)
	case state == finished && con:
		l.cfg.Refused(string(noReply))
	}
}

// serve handles a request on a worker.
func (l *Listener) serve(t *task) {
	p := t.peer
	out, after := l.cfg.Serve(p, &t.msg, t.arrived)
	mid := uint16(t.msg.MessageID)
	out.Type, out.MessageID, out.Token = message.Acknowledgement, t.msg.MessageID, t.msg.Token
	if t.msg.Type == message.NonConfirmable {
		p.mu.Lock()
		p.nextID++
		out.Type, out.MessageID = message.NonConfirmable, int32(p.nextID)
		p.mu.Unlock()
	}
	b := encode(out)

	now, stored := l.tick(l.cfg.now()), b
	size := reply{b: b}.size()
	p.mu.Lock()
	if !l.memory.take(!p.registered, size) {
		unreg := !p.registered
		p.mu.Unlock()
		ok := l.reclaim(unreg, size, now)
		p.mu.Lock()
		if !ok || !l.memory.take(!p.registered, size) {
			stored, size = nil, 0
		}
	}
	p.charged += size
	p.dedup.finish(mid, stored)
	p.settle()
	if out.Code >= codes.Created && out.Code < codes.BadRequest {
		p.useful = now
	}
	s := p.sock
	p.mu.Unlock()
	_ = l.send(s, b, p.route, p.source)
	after()

	p.mu.Lock()
	p.busy--
	p.seen = l.tick(l.cfg.now())
	p.mu.Unlock()
}

// encode returns m in a buffer of its own size, which is kept for copies.
func encode(m message.Message) []byte {
	size, err := coder.DefaultCoder.Size(m)
	if err == nil {
		b := make([]byte, size)
		if _, err = coder.DefaultCoder.Encode(m, b); err == nil {
			return b
		}
	}
	// Only an option or token that CoAP does not allow gets here.
	b := []byte{0x40 | byte(m.Type)<<4 | byte(len(m.Token)), byte(codes.InternalServerError)}
	return append(binary.BigEndian.AppendUint16(b, uint16(m.MessageID)), m.Token...)
}

// received is a message in a buffer of its own, which is used again once
// the message has been handled.
type received struct {
	arrived time.Time
	msg     message.Message // refers to b
	b       []byte
	options message.Options
}

const taskBuffer = 2 << 10

var tasks = sync.Pool{New: func() any {
	return &task{received: received{b: make([]byte, 0, taskBuffer), options: make(message.Options, 0, 16)}}
}}

// Poison makes released buffers unusable, to find what still refers to them.
// Only for tests; set it before the first listener.
var Poison bool

func newTask(b []byte) *task {
	t := tasks.Get().(*task)
	t.b = append(t.b[:0], b...)
	return t
}

func (t *task) decode() error {
	for {
		t.msg.Options = t.options
		_, err := coder.DefaultCoder.Decode(t.b, &t.msg)
		if !errors.Is(err, message.ErrOptionsTooSmall) {
			return err
		}
		t.options = make(message.Options, 0, max(16, 2*cap(t.options)))
	}
}

// release gives back the buffers of t, which is not used after it.
func (t *task) release() {
	if Poison {
		for i := range t.b {
			t.b[i] = 0xa5
		}
	}
	b, o := t.b[:0], t.options[:0]
	if cap(b) > taskBuffer || cap(o) > 64 {
		return
	}
	*t = task{received: received{b: b, options: o}}
	tasks.Put(t)
}
