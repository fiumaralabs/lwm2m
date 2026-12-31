package coap

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/fiumaralabs/lwm2m/server"
	"github.com/plgd-dev/go-coap/v3/net/blockwise"
	"github.com/plgd-dev/go-coap/v3/udp/client"
)

// transfer fetches the rest of a notification larger than one block.
type transfer struct {
	cc     *client.Conn
	msg    *server.Message // block 0, and then the blocks after it
	etag   []byte
	szx    blockwise.SZX
	ctx    context.Context
	cancel context.CancelFunc
}

// transfers holds at most one transfer per observation: that of its newest
// notification. The transfers of a connection run one after the other on one
// goroutine, since NSTART allows one request at a time anyway (RFC 7252 §4.7).
// So a device cannot make the server hold more than one block per observation
// and one goroutine.
type transfers struct {
	mu      sync.Mutex
	current map[string]*transfer         // by token: a device can change its address
	waiting map[*client.Conn][]*transfer // has the key while a goroutine runs
}

// arrived notes a notification of the observation with token, whose Observe
// value is seq, at time at, and ends the transfer of an older one. next is the
// transfer it needs, or nil if it is complete; it ends with the observation.
// arrived reports false, and changes nothing, if a newer notification has
// arrived before (RFC 7641 §3.4).
func (b *Binding) arrived(token []byte, seq *uint32, at time.Time, next *transfer) bool {
	q := &b.transfers
	q.mu.Lock()
	defer q.mu.Unlock()
	if seq != nil && !b.srv.NoteNotification(token, *seq, at) {
		return false
	}
	k := string(token)
	if old := q.current[k]; old != nil {
		old.cancel()
		delete(q.current, k)
		if w, ok := q.waiting[old.cc]; ok {
			q.waiting[old.cc] = slices.DeleteFunc(w, func(t *transfer) bool { return t == old })
		}
	}
	if next != nil {
		ctx, cancel := context.WithCancel(next.cc.Context())
		stop := context.AfterFunc(b.srv.ObservationContext(token), cancel)
		next.ctx, next.cancel = ctx, func() { stop(); cancel() }
		q.current[k] = next
	}
	return true
}

// start queues t, unless a newer notification has ended it.
func (b *Binding) start(t *transfer) {
	q := &b.transfers
	q.mu.Lock()
	if q.current[string(t.msg.Token)] != t {
		q.mu.Unlock()
		return
	}
	w, running := q.waiting[t.cc]
	q.waiting[t.cc] = append(w, t)
	q.mu.Unlock()
	if running {
		return
	}
	b.handlers.Add(1) // processUDP, which runs this, holds one
	if !t.cc.GoReceivedMessageHandler(func() {
		defer b.handlers.Done()
		for t := q.next(t.cc); t != nil; t = q.next(t.cc) {
			b.runTransfer(t)
		}
	}) { // the connection is closed
		for t := q.next(t.cc); t != nil; t = q.next(t.cc) {
			q.finish(t)
		}
		b.handlers.Done()
	}
}

// next takes the next transfer of cc, or ends its queue.
func (q *transfers) next(cc *client.Conn) *transfer {
	q.mu.Lock()
	defer q.mu.Unlock()
	w := q.waiting[cc]
	if len(w) == 0 {
		delete(q.waiting, cc)
		return nil
	}
	q.waiting[cc] = w[1:]
	return w[0]
}

// finish forgets t and reports whether it was still the newest.
func (q *transfers) finish(t *transfer) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	t.cancel()
	k := string(t.msg.Token)
	if q.current[k] != t {
		return false
	}
	delete(q.current, k)
	return true
}
