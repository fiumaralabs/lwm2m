package coap

import (
	"container/list"
	"log"
	"sync"
	"time"

	"github.com/plgd-dev/go-coap/v3/udp/client"
)

// peerLimit bounds the peers without a registration of one UDP or DTLS
// listener (#997). Anyone can create one on plain UDP, by sending a request
// from a new or forged address.
//
// At the limit the longest idle peer is closed to admit a new one, so that a
// device can still register during a flood. A peer is not closed while it has a
// message queued or running, so not during its Register, or a request of ours in
// flight. If no peer can be closed, the
// new one is refused. Closing a peer forgets its message IDs, also those of a
// request that had an effect; otherwise registering one endpoint from many
// addresses would fill the limit for 247 s (#1007).
//
// mu may be held while asking whether a peer is registered or idle, which only
// looks things up in memory, but not while closing one.
type peerLimit struct {
	max int

	mu       sync.Mutex
	idle     list.List // of *coapPeer without a registration, longest idle first
	reserved int       // admitted, but not in idle yet
	logged   time.Time
}

// evictionScan is how many peers one admission looks at, so that a new address
// costs constant time.
const evictionScan = 16

// reserve makes room for a new peer and reports whether there is. The caller
// then calls settle.
func (l *peerLimit) reserve() bool {
	evict, ok := l.choose()
	for _, p := range evict {
		_ = p.cc.Close()
	}
	return ok
}

// choose returns the peers to close for a new one, and whether it has room then.
func (l *peerLimit) choose() (evict []*coapPeer, ok bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	full := l.idle.Len()+l.reserved >= l.max
	for range evictionScan {
		e := l.idle.Front()
		if e == nil || l.idle.Len()+l.reserved < l.max {
			break
		}
		p := e.Value.(*coapPeer)
		if cc, ok := p.cc.(*client.Conn); ok && !cc.Idle() {
			l.idle.MoveToBack(e)
			continue
		}
		l.idle.Remove(e)
		p.unregistered, p.closing = nil, true
		evict = append(evict, p)
	}
	// More than one can be over the limit, when many registrations end at once.
	ok = !full || len(evict) > 0
	if ok {
		l.reserved++
	}
	if now := time.Now(); full && now.Sub(l.logged) >= time.Minute {
		l.logged = now
		log.Printf("coap: %d peers without a registration, the limit: closing idle ones to admit new ones", l.max)
	}
	return evict, ok
}

// settle ends the reservation of p.
func (l *peerLimit) settle(p *coapPeer) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.reserved--
	l.updateLocked(p)
}

// updateLocked counts p if it has no registration.
func (l *peerLimit) updateLocked(p *coapPeer) {
	switch counts := !p.closing && !p.closed && !p.registered(); {
	case counts && p.unregistered == nil:
		p.unregistered = l.idle.PushBack(p)
	case !counts && p.unregistered != nil:
		l.idle.Remove(p.unregistered)
		p.unregistered = nil
	}
}

// receive notes that p has sent a message, and reports false if p is about to
// be closed: a Register must not succeed on it. A message that arrived before p
// was chosen kept it from being idle, so it is not lost here.
func (p *coapPeer) receive() bool {
	l := p.limit
	if l == nil {
		return true
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if p.unregistered != nil {
		l.idle.MoveToBack(p.unregistered)
	}
	return !p.closing
}

// expire closes p after the idle time, unless it is registered or busy.
func (l *peerLimit) expire(p *coapPeer) {
	l.mu.Lock()
	cc, ok := p.cc.(*client.Conn)
	if ok && !cc.Idle() || p.registered() { // busy: a Register can wait for a slow store
		l.mu.Unlock()
		return
	}
	p.closing = true
	l.updateLocked(p)
	l.mu.Unlock()
	_ = p.cc.Close()
}

// forget stops counting p, whose connection has ended.
func (l *peerLimit) forget(p *coapPeer) {
	l.mu.Lock()
	defer l.mu.Unlock()
	p.closed = true
	l.updateLocked(p)
}

// RegistrationChanged implements server.RegistrationPeer.
func (p *coapPeer) RegistrationChanged() {
	if l := p.limit; l != nil {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.updateLocked(p)
	}
}

// RegistrationChanged implements server.RegistrationPeer.
func (p *oscorePeer) RegistrationChanged() {
	if base, ok := p.base.(*coapPeer); ok {
		base.RegistrationChanged()
	}
}

// newUDPPeer is the OnNewConn callback of a UDP listener, which has reserved
// room for cc.
func (b *Binding) newUDPPeer(l *peerLimit) func(*client.Conn) {
	return func(cc *client.Conn) {
		p := b.peer(cc, "U")
		p.limit = l
		attachUDP(cc) // first: a peer is not closed before its first message
		l.settle(p)
	}
}

// newDTLSPeer is the OnNewConn callback of a DTLS listener, called when the
// handshake is complete.
func (b *Binding) newDTLSPeer(l *peerLimit) func(*client.Conn) {
	return func(cc *client.Conn) {
		if !l.reserve() {
			_ = cc.Close()
			return
		}
		p := b.peer(cc, "U")
		p.limit = l
		l.settle(p)
	}
}
