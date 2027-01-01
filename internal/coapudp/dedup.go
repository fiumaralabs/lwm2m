// Package coapudp is a CoAP message layer for plain UDP without a goroutine or
// socket per device (doc/design/udp-transport.md). It knows CoAP, not LwM2M:
// transport/coap connects it to the server core.
package coapudp

import (
	"sync/atomic"
	"time"
)

// tick is the unit of the times kept per message: 100 ms since a moment before
// the listener started.
type tick uint32

const (
	tickLength = 100 * time.Millisecond

	// lifetime is EXCHANGE_LIFETIME (RFC 7252 §4.8.2): how long a copy of a
	// message can still arrive.
	lifetime tick = 2470

	// maxIDs is how many message IDs a peer keeps one by one. A peer with more,
	// so with over 4 messages per second, gets idMaps.
	maxIDs = 1024
	minIDs = 8
	idSize = 8

	maxReplies    = 32
	maxReplyBytes = 4 << 10
	replyOverhead = 48 // of a stored reply, besides its bytes
)

// since returns the time from t to u. Times of two readers can be slightly out
// of order, so it can be negative.
func (u tick) since(t tick) int32 { return int32(u - t) }

// dedup finds repeated messages of one peer (RFC 7252 §4.5). A message ID that
// had an effect is remembered for its lifetime, also when its reply is not. The
// caller holds the peer's lock.
//
// The peer's messages are handled one at a time in order of arrival, so ids is
// in that order too.
type dedup struct {
	progress []id // queued or being handled; these do not expire
	ids      idRing
	maps     *idMaps // replaces ids
	last     tick    // latest arrival
	replies  []reply // oldest first
	bytes    int     // of replies
}

type id struct {
	at           tick
	mid          uint16
	notification bool
}

type reply struct {
	at  tick
	mid uint16
	b   []byte
}

func (r reply) size() int { return len(r.b) + replyOverhead }

type state uint8

const (
	unseen     state = iota
	inProgress       // its reply will follow
	finished
)

// find looks up a message ID. A finished request can have a reply to repeat.
func (d *dedup) find(mid uint16, now tick) (s state, notification bool, again []byte) {
	for _, e := range d.progress {
		if e.mid == mid {
			return inProgress, e.notification, nil
		}
	}
	d.expire(now)
	var ok bool
	if d.maps != nil {
		notification, ok = d.maps.find(mid)
	} else {
		notification, ok = d.ids.find(mid)
	}
	if !ok {
		return unseen, false, nil
	}
	for _, r := range d.replies {
		if r.mid == mid {
			return finished, notification, r.b
		}
	}
	return finished, notification, nil
}

// growth is how much more memory start needs for one more message.
func (d *dedup) growth(now tick) int {
	d.expire(now)
	n := d.ids.n + len(d.progress) + 1
	switch {
	case d.maps != nil:
		return 0
	case n > maxIDs:
		return idMapsSize
	case n > len(d.ids.buf):
		return (d.ids.grown() - len(d.ids.buf)) * idSize
	}
	return 0
}

// start remembers a new message, for which there is memory of size growth.
// Nothing after this can fail for lack of memory.
func (d *dedup) start(mid uint16, notification bool, at tick) {
	if d.maps == nil {
		switch n := d.ids.n + len(d.progress) + 1; {
		case n > maxIDs:
			d.maps = &idMaps{}
			d.maps.advance(at)
			for d.ids.n > 0 {
				d.maps.add(d.ids.pop())
			}
			d.ids = idRing{}
		case n > len(d.ids.buf):
			d.ids.resize(d.ids.grown())
		}
	}
	if d.last.since(at) < 0 {
		d.last = at
	}
	d.progress = append(d.progress, id{at, mid, notification})
}

// take removes a message that is in progress.
func (d *dedup) take(mid uint16) (id, bool) {
	for i, e := range d.progress {
		if e.mid == mid {
			d.progress = append(d.progress[:i], d.progress[i+1:]...)
			return e, true
		}
	}
	return id{}, false
}

// finish ends the handling of a message. Its reply, if not nil, is repeated for
// copies; the oldest ones make room for it.
func (d *dedup) finish(mid uint16, b []byte) {
	e, ok := d.take(mid)
	if !ok {
		return
	}
	if d.maps != nil {
		d.maps.add(e)
	} else {
		d.ids.push(e)
	}
	// A reply to an earlier message with this ID, which has expired.
	for i, r := range d.replies {
		if r.mid == mid {
			d.dropReplies(i, i+1)
			break
		}
	}
	r := reply{e.at, mid, b}
	if b == nil || r.size() > maxReplyBytes {
		return
	}
	n := 0
	for free := d.bytes; n < len(d.replies) && (len(d.replies)-n >= maxReplies || free+r.size() > maxReplyBytes); n++ {
		free -= d.replies[n].size()
	}
	d.dropReplies(0, n)
	d.replies = append(d.replies, r)
	d.bytes += r.size()
}

// forget removes a message that had no effect, so that a copy is handled.
func (d *dedup) forget(mid uint16) { d.take(mid) }

func (d *dedup) dropReplies(from, to int) {
	if from == to {
		return
	}
	for _, r := range d.replies[from:to] {
		d.bytes -= r.size()
	}
	rest := append(d.replies[:from], d.replies[to:]...)
	clear(d.replies[len(rest):])
	d.replies = rest
	if len(rest) == 0 {
		d.replies = nil
	}
}

// dropOldReplies drops the replies to messages that arrived at t or earlier.
func (d *dedup) dropOldReplies(t tick) {
	n := 0
	for n < len(d.replies) && t.since(d.replies[n].at) >= 0 {
		n++
	}
	d.dropReplies(0, n)
}

// expire forgets what has reached the end of its lifetime.
func (d *dedup) expire(now tick) {
	for d.ids.n > 0 && now.since(d.ids.front().at) > int32(lifetime) {
		d.ids.pop()
	}
	if d.maps != nil {
		if d.maps.advance(now); len(d.progress) == 0 && now.since(d.last) > int32(lifetime) {
			d.maps = nil
		}
	}
	if len(d.replies) > 0 && now.since(d.replies[0].at) > int32(lifetime) {
		d.dropOldReplies(now - lifetime - 1)
	}
}

// shrink gives back the memory of a peer that has been silent.
func (d *dedup) shrink(now tick) {
	if d.expire(now); d.ids.n == 0 && len(d.progress) == 0 {
		d.ids, d.progress = idRing{}, nil
	}
}

// size is the memory in use, as counted by memory.
func (d *dedup) size() int {
	n := len(d.ids.buf)*idSize + d.bytes
	if d.maps != nil {
		n += idMapsSize
	}
	return n
}

// idRing holds IDs in order of arrival.
type idRing struct {
	buf     []id
	head, n int
}

func (r *idRing) grown() int { return min(max(minIDs, 2*len(r.buf)), maxIDs) }

func (r *idRing) resize(size int) {
	buf := make([]id, size)
	n := r.n
	for i := range n {
		buf[i] = r.pop()
	}
	*r = idRing{buf: buf, n: n}
}

func (r *idRing) front() id { return r.buf[r.head] }

func (r *idRing) push(e id) {
	r.buf[(r.head+r.n)%len(r.buf)] = e
	r.n++
}

func (r *idRing) pop() id {
	e := r.buf[r.head]
	r.head = (r.head + 1) % len(r.buf)
	r.n--
	return e
}

func (r *idRing) find(mid uint16) (notification, ok bool) {
	// The latest first: mid can be there twice for a moment, and a copy is
	// more likely one of a recent message.
	for i := r.n - 1; i >= 0; i-- {
		if e := r.buf[(r.head+i)%len(r.buf)]; e.mid == mid {
			return e.notification, true
		}
	}
	return false, false
}

// idMaps holds any number of IDs in constant memory: a bitmap of all IDs for
// each of the last eight periods of 31 s. It forgets an ID after 217 to 248 s.
type idMaps struct {
	seen          [8]idMap
	notifications idMap
	period        tick // the current one
}

type idMap [1 << 16 / 64]uint64

const (
	periodLength tick = 310
	idMapsSize        = 9 * (1 << 16 / 8)
)

func (m *idMap) has(mid uint16) bool { return m[mid/64]&(1<<(mid%64)) != 0 }

func (m *idMap) set(mid uint16, v bool) {
	if v {
		m[mid/64] |= 1 << (mid % 64)
	} else {
		m[mid/64] &^= 1 << (mid % 64)
	}
}

func (m *idMaps) advance(now tick) {
	p := now / periodLength
	for i := tick(0); m.period < p && i < 8; i++ {
		m.seen[(p-i)%8] = idMap{}
		if p-i == m.period+1 {
			break
		}
	}
	m.period = max(m.period, p)
}

func (m *idMaps) add(e id) {
	p := e.at / periodLength
	if m.period >= p+8 {
		return // handled for longer than its lifetime
	}
	m.advance(e.at)
	m.seen[p%8].set(e.mid, true)
	m.notifications.set(e.mid, e.notification)
}

func (m *idMaps) find(mid uint16) (notification, ok bool) {
	for i := range m.seen {
		if m.seen[i].has(mid) {
			return m.notifications.has(mid), true
		}
	}
	return false, false
}

// memory is the budget for dedup of all peers of a listener. Peers without a
// registration have a part of it. It counts only what is large or numerous: IDs,
// bitmaps and replies.
type memory struct {
	max   [2]int64 // in total, and of unregistered peers
	used  [2]atomic.Int64
	reply [2]atomic.Int64 // the part that replies take
}

const (
	total            = 0
	unregisteredPart = 1
)

// take reserves n bytes for a peer, or reports that they do not fit.
func (m *memory) take(unreg bool, n int) bool {
	if m.used[total].Add(int64(n)) > m.max[total] {
		m.used[total].Add(-int64(n))
		return false
	}
	if unreg && m.used[unregisteredPart].Add(int64(n)) > m.max[unregisteredPart] {
		m.used[unregisteredPart].Add(-int64(n))
		m.used[total].Add(-int64(n))
		return false
	}
	return true
}

// add counts n bytes, of which replies are for stored replies, without a check.
// Both can be negative.
func (m *memory) add(unreg bool, n, replies int) {
	m.used[total].Add(int64(n))
	m.reply[total].Add(int64(replies))
	if unreg {
		m.used[unregisteredPart].Add(int64(n))
		m.reply[unregisteredPart].Add(int64(replies))
	}
}

// move counts a peer's bytes as those of a peer with or without a registration.
func (m *memory) move(unreg bool, n, replies int) {
	if !unreg {
		n, replies = -n, -replies
	}
	m.used[unregisteredPart].Add(int64(n))
	m.reply[unregisteredPart].Add(int64(replies))
}
