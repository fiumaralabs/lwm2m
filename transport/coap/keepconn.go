package coap

import (
	"slices"
	"sync"
	"time"

	"github.com/plgd-dev/go-coap/v3/options"
	"github.com/plgd-dev/go-coap/v3/udp/client"
)

// idleClose is how long a UDP/DTLS connection with no registration on it
// may stay silent (go-coap's default).
const idleClose = 16 * time.Second

// heldConns keeps the connections that carry a live registration open.
// go-coap closes a UDP/DTLS connection after 16 s without traffic; for a
// registered client that discards its DTLS session (and Connection ID)
// between Updates, so every later downlink fails and the client has to
// handshake again (T §5.2.8: the session lasts for the registration).
// Found by the Zephyr interop suite: queue-mode and idle clients. The core
// tracks which sessions carry a registration (Server.Registered).
type heldConns struct {
	idle time.Duration // 0 = idleClose; set before Listen*
}

func (h *heldConns) limit() time.Duration {
	if h.idle == 0 {
		return idleClose
	}
	return h.idle
}

// monitor is the inactivity option for the UDP and DTLS listeners. A held
// connection is checked again on every tick until its registration ends.
func (b *Binding) monitor() options.InactivityMonitorOpt[func(*client.Conn)] {
	return options.WithInactivityMonitor(b.held.limit(), func(cc *client.Conn) {
		if p, ok := b.peers.Load(cc); ok && p.(*coapPeer).limit != nil {
			p.(*coapPeer).limit.expire(p.(*coapPeer))
		}
	})
}

// protectedPeers are the OSCORE peers of one session. A device that
// registered with OSCORE is registered as its oscorePeer, not as the
// coapPeer under it.
type protectedPeers struct {
	mu sync.Mutex
	l  []*oscorePeer // usually one
}

// add adds p and forgets peers whose context was replaced or removed,
// unless a registration still uses them.
func (s *protectedPeers) add(p *oscorePeer) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.l = append(slices.DeleteFunc(s.l, func(q *oscorePeer) bool {
		current, ok := q.o.Get(q.e.Name)
		return (!ok || current != q.e) && !q.o.b.srv.Registered(q)
	}), p)
}

// registered reports whether the session carries a live registration, with
// or without OSCORE.
func (p *coapPeer) registered() bool {
	if p.b.srv.Registered(p) {
		return true
	}
	p.protected.mu.Lock()
	defer p.protected.mu.Unlock()
	return slices.ContainsFunc(p.protected.l, func(q *oscorePeer) bool { return p.b.srv.Registered(q) })
}
