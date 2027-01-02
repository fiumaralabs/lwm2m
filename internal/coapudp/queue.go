package coapudp

import "sync"

// class is the kind of traffic a message belongs to. Each has its own share of
// the queue and of the workers, so that slow requests of one do not stop the
// others.
type class uint8

const (
	// established is everything from a device with a registration, except a
	// Register. Nothing else can take its share.
	established class = iota
	// fresh is everything else from a peer without a registration.
	fresh
	// admission is a Register, of any peer: it may wait for a slow admission
	// service.
	admission
	classes
)

// limits of the queue. Those of fresh include the Registers.
type limits struct {
	perPeer int // messages that wait, per peer
	perName int // and per name and class
	queued  [classes]int
	workers [classes]int // established: all of them
}

// defaultLimits are for registers Registers at the same time.
func defaultLimits(registers int) limits {
	return limits{
		perPeer: 16,
		perName: 4,
		queued:  [classes]int{8192, 4096, 2048},
		workers: [classes]int{registers + 192, registers + 128, registers},
	}
}

// task is one message from its arrival until it has been handled.
type task struct {
	received
	peer  *Peer
	class class
	line  *line // nil without a name
	turn  uint64
	next  *task // in the one list it is in
}

type taskList struct{ head, tail *task }

func (l *taskList) push(t *task) {
	t.next = nil
	if l.tail == nil {
		l.head = t
	} else {
		l.tail.next = t
	}
	l.tail = t
}

func (l *taskList) pop() *task {
	t := l.head
	if t == nil {
		return nil
	}
	if l.head = t.next; l.head == nil {
		l.tail = nil
	}
	t.next = nil
	return t
}

// backlog is a peer's part of the queue. Its messages are handled one at a time
// in order of arrival. It is guarded by queue.mu.
type backlog struct {
	tasks   taskList // behind the current one
	waiting int      // all that are not with a worker
	current bool     // one is in a line, ready, or with a worker
}

// line is the queue of a name: an endpoint name for Registers, a location for
// Updates and De-registers. The core handles one of them at a time, so a second
// worker would only wait. One message has the name's turn; the next ones wait
// without a worker. There is one line per name and class, so that a device does
// not wait behind an unknown address that uses its location.
type line struct {
	lineKey
	taken   bool // the turn
	tasks   taskList
	waiting int // all that are not with a worker, also those behind others of their peer
}

type lineKey struct {
	class class
	name  string
}

// queue hands messages to workers.
type queue struct {
	limits
	run func(*task) // handles a message, on a worker

	mu      sync.Mutex
	ready   [classes]taskList // first of their peer, and with the turn of their name
	turns   uint64            // puts ready tasks of different classes in order
	waiting [classes]int
	running [classes]int
	lines   map[lineKey]*line
	spare   []*line
	idle    []chan *task // of workers; the last one to become idle is used first
	workers sync.WaitGroup
	closed  bool
}

// refusal is why a message was not queued.
type refusal string

const (
	queuedOK   refusal = ""
	peerFull   refusal = "peer_queue"
	nameFull   refusal = "name_queue"
	queueFull  refusal = "queue"
	isClosed   refusal = "closed"
	memoryFull refusal = "memory"
	peersFull  refusal = "peers"
	noReply    refusal = "reply_dropped" // to a copy, whose reply is not kept any more
)

// add queues t, or refuses it without a trace. name is empty for a message that
// needs no line.
func (q *queue) add(t *task, name string) refusal {
	q.mu.Lock()
	defer q.mu.Unlock()
	p := &t.peer.backlog
	fromNew := q.waiting[fresh] + q.waiting[admission]
	switch {
	case q.closed:
		return isClosed
	case p.waiting >= q.perPeer:
		return peerFull
	case fromNew+q.waiting[established] >= q.queued[established],
		t.class != established && fromNew >= q.queued[fresh],
		t.class == admission && q.waiting[admission] >= q.queued[admission]:
		return queueFull
	}
	if name != "" {
		k := lineKey{t.class, name}
		l := q.lines[k]
		if l == nil {
			l = q.newLine(k)
		} else if l.waiting >= q.perName {
			return nameFull
		}
		l.waiting++
		t.line = l
	}
	p.waiting++
	q.waiting[t.class]++
	if p.current {
		p.tasks.push(t)
	} else {
		q.first(t)
	}
	q.dispatch()
	return queuedOK
}

// first is called when t is the first of its peer: it joins its line.
func (q *queue) first(t *task) {
	t.peer.backlog.current = true
	if l := t.line; l != nil {
		if l.taken {
			l.tasks.push(t)
			return
		}
		l.taken = true
	}
	q.makeReady(t)
}

func (q *queue) makeReady(t *task) {
	q.turns++
	t.turn = q.turns
	q.ready[t.class].push(t)
}

// take returns the longest ready task that may have a worker now.
func (q *queue) take() *task {
	if q.closed {
		return nil
	}
	best := classes
	fromNew := q.running[fresh] + q.running[admission]
	for c := range classes {
		h := q.ready[c].head
		if h == nil || best < classes && h.turn > q.ready[best].head.turn ||
			c != established && fromNew >= q.limits.workers[fresh] ||
			c == admission && q.running[admission] >= q.limits.workers[admission] {
			continue
		}
		best = c
	}
	if best == classes {
		return nil
	}
	t := q.ready[best].pop()
	q.running[best]++
	q.waiting[best]--
	t.peer.backlog.waiting--
	if t.line != nil {
		t.line.waiting--
	}
	return t
}

// dispatch gives ready tasks to idle workers, and starts workers up to the limit.
func (q *queue) dispatch() {
	for {
		n := len(q.idle)
		if n == 0 && q.running[established]+q.running[fresh]+q.running[admission] >= q.limits.workers[established] {
			return
		}
		t := q.take()
		if t == nil {
			return
		}
		if n > 0 {
			q.idle[n-1] <- t // has room: the worker is idle
			q.idle = q.idle[:n-1]
			continue
		}
		q.workers.Go(func() { q.work(t) })
	}
}

func (q *queue) work(t *task) {
	wake := make(chan *task, 1)
	for t != nil {
		q.run(t)
		q.mu.Lock()
		q.done(t)
		next := q.take()
		q.dispatch()
		if next == nil && !q.closed {
			q.idle = append(q.idle, wake)
			q.mu.Unlock()
			next = <-wake // nil when the queue closes
		} else {
			q.mu.Unlock()
		}
		t.release()
		t = next
	}
}

// done passes on the turn of t's name, and lets the next message of its peer go
// first. A busy name goes to the back after each message.
func (q *queue) done(t *task) {
	q.running[t.class]--
	if l := t.line; l != nil {
		if next := l.tasks.pop(); next != nil {
			q.makeReady(next)
		} else if l.taken = false; l.waiting == 0 {
			q.dropLine(l)
		}
	}
	p := &t.peer.backlog
	if next := p.tasks.pop(); next != nil {
		q.first(next)
	} else {
		p.current = false
	}
}

func (q *queue) newLine(k lineKey) *line {
	l := &line{}
	if n := len(q.spare); n > 0 {
		l, q.spare = q.spare[n-1], q.spare[:n-1]
	}
	l.lineKey = k
	q.lines[k] = l
	return l
}

func (q *queue) dropLine(l *line) {
	delete(q.lines, l.lineKey)
	*l = line{}
	if len(q.spare) < 64 {
		q.spare = append(q.spare, l)
	}
}

// close discards the messages that no worker has started. wait returns when the
// workers are done with the others.
func (q *queue) close() {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		return
	}
	q.closed = true
	for _, wake := range q.idle {
		close(wake)
	}
	q.idle = nil
}

func (q *queue) wait() { q.workers.Wait() }
