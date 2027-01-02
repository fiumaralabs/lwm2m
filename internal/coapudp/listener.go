package coapudp

import (
	"encoding/binary"
	"errors"
	"hash/maphash"
	"net"
	"sync"
	"sync/atomic"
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
	// Observed reports whether a notification with this token may come over
	// plain UDP. It must not block.
	Observed func(token []byte) bool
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
	readers int
	queue   limits
	memory  [2]int64
	now     func() time.Time
}

const (
	maxMemory             = 256 << 20
	maxMemoryUnregistered = 64 << 20

	// option numbers that are refused until they are supported
	optOSCORE message.OptionID = 9
)

// Listener serves CoAP over plain UDP on one address.
type Listener struct {
	cfg     Config
	idle    tick
	start   time.Time
	sockets []*socket
	send    func(*socket, []byte, route, []byte) error

	peers  peers
	queue  queue
	memory memory

	reclaiming  sync.Mutex
	nextReclaim int // shard

	closed  atomic.Bool
	readers sync.WaitGroup
	stop    chan struct{} // ends the timer
	timer   sync.WaitGroup
}

func newListener(cfg Config) *Listener {
	if cfg.readers == 0 {
		cfg.readers = defaultReaders()
	}
	if cfg.queue == (limits{}) {
		cfg.queue = defaultLimits(cfg.Registers)
	}
	if cfg.memory == [2]int64{} {
		cfg.memory = [2]int64{maxMemory, maxMemoryUnregistered}
	}
	if cfg.now == nil {
		cfg.now = time.Now
	}
	l := &Listener{cfg: cfg, idle: max(1, tick(cfg.Idle/tickLength)), start: cfg.now(), stop: make(chan struct{}),
		send: (*socket).write, memory: memory{max: cfg.memory}}
	l.queue = queue{limits: cfg.queue, run: l.serve, lines: map[lineKey]*line{}}
	l.peers.seed, l.peers.max = maphash.MakeSeed(), cfg.MaxUnregistered
	for i := range l.peers.shards {
		l.peers.shards[i].m = map[route]*Peer{}
	}
	return l
}

// Listen starts serving on addr.
func Listen(addr string, cfg Config) (*Listener, error) {
	l := newListener(cfg)
	var err error
	if l.sockets, err = listen(addr, l.cfg.readers); err != nil {
		return nil, err
	}
	for _, s := range l.sockets {
		l.readers.Go(func() { l.read(s) })
	}
	l.timer.Go(func() {
		t := time.NewTicker(tickLength)
		defer t.Stop()
		for i := 0; ; i = (i + 1) % shardCount {
			select {
			case <-t.C:
				l.sweep(i, l.tick(l.cfg.now()))
			case <-l.stop:
				return
			}
		}
	})
	return l, nil
}

// Addr returns the address that Listen has bound.
func (l *Listener) Addr() net.Addr { return l.sockets[0].conn.LocalAddr() }

// Peers returns how many addresses the listener keeps state for.
func (l *Listener) Peers() int { return l.peers.count() }

// Memory returns the bytes that are kept to recognise repeated messages.
func (l *Listener) Memory() int64 { return l.memory.used[total].Load() }

// CheckIdle drops idle peers as if this much more time had passed. For tests.
func (l *Listener) CheckIdle(later time.Duration) {
	for i := range shardCount {
		l.sweep(i, l.tick(l.cfg.now().Add(later)))
	}
}

// Stop makes the listener take no more messages. Those that are queued are
// discarded without an answer, so their devices send them again, perhaps to the
// next process.
func (l *Listener) Stop() {
	if l.closed.Swap(true) {
		return
	}
	l.queue.close()
	for _, s := range l.sockets {
		_ = s.conn.SetReadDeadline(time.Unix(1, 0)) // they stay open for the last replies
	}
}

// Wait returns when the running handlers are done, with their replies sent and
// their follow-up actions. Call Stop first, and Wait once.
func (l *Listener) Wait() error {
	l.readers.Wait()
	l.queue.wait()
	close(l.stop)
	l.timer.Wait()
	var errs []error
	for _, s := range l.sockets {
		errs = append(errs, s.conn.Close())
	}
	return errors.Join(errs...)
}

// tick is the time t. It does not start at 0, which means never in Peer.useful.
func (l *Listener) tick(t time.Time) tick { return 10*lifetime + tick(t.Sub(l.start)/tickLength) }

func (l *Listener) read(s *socket) {
	b := make([]byte, 1<<16)
	for {
		n, r, ok, err := s.read(b)
		switch {
		case l.closed.Load() || err != nil && socketClosed(err):
			return
		case err != nil: // of one datagram, such as an ICMP message
			time.Sleep(time.Millisecond)
		case ok:
			l.receive(s, b[:n], r)
		}
	}
}

// receive handles datagram b as far as that cannot block. Until there is a peer
// for a request, answers need no state and are no larger than b.
func (l *Listener) receive(s *socket, b []byte, r route) {
	if len(b) < 4 || b[0]>>6 != 1 {
		return
	}
	typ, code := message.Type(b[0]>>4&3), codes.Code(b[1])
	con := typ == message.Confirmable
	if !con && typ != message.NonConfirmable {
		return // an ACK or Reset: we send no requests yet
	}
	request, notification := code >= 1 && code < 32, code >= 64 && code < 192
	t := newTask(b)
	if !request && !notification || t.decode() != nil { // also a ping
		t.release()
		if con {
			l.reset(s, b, r)
		}
		return
	}
	opts := t.msg.Options
	switch {
	case notification:
		switch {
		case opts.HasOption(optOSCORE): // cannot be verified yet
		case l.cfg.Observed(t.msg.Token):
			l.cfg.Refused("notification") // not supported yet
		default:
			l.reset(s, b, r)
		}
	case opts.HasOption(optOSCORE):
		l.badOption(s, b, r, "OSCORE is not supported")
	case opts.HasOption(message.Block1), opts.HasOption(message.QBlock1):
		l.badOption(s, b, r, "Block1 is not supported")
	default:
		l.request(s, t, r)
		return
	}
	t.release()
}

func (l *Listener) reset(s *socket, b []byte, r route) {
	_ = l.send(s, []byte{0x40 | byte(message.Reset)<<4, 0, b[2], b[3]}, r, r.source())
}

// badOption answers a CON with 4.02 and a diagnostic payload, as far as that fits
// in the length of the request. A NON is ignored (RFC 7252 §5.4.1).
func (l *Listener) badOption(s *socket, b []byte, r route, diagnostic string) {
	if message.Type(b[0]>>4&3) != message.Confirmable {
		return
	}
	header := 4 + int(b[0]&0xf)
	out := append([]byte{b[0]&0xcf | byte(message.Acknowledgement)<<4, byte(codes.BadOption)}, b[2:header]...)
	if room := len(b) - header - 1; room > 0 {
		out = append(append(out, 0xff), diagnostic[:min(room, len(diagnostic))]...)
	}
	_ = l.send(s, out, r, r.source())
}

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
