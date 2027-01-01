package server

import (
	"context"
	"errors"
	"sync"
	"time"
)

// ErrQueueDropped is returned to requests waiting for a queue-mode client
// whose registration ended.
var ErrQueueDropped = errors.New("server: registration ended while the request was queued")

// queues implements queue mode (T §6.5): requests to a sleeping client wait
// until it next talks to the server, then go out one at a time (QM-02).
type queues struct {
	s  *Server
	mu sync.Mutex
	m  map[string]*clientQueue
}

type clientQueue struct {
	serial     chan struct{} // NSTART=1: one outstanding request (QM-02)
	mu         sync.Mutex
	awakeUntil time.Time
	wakeCh     chan struct{}
	ended      chan struct{}
	dropped    bool
	movedTo    string // ID of the registration that replaced this one, if any
}

func newQueues(s *Server) *queues { return &queues{s: s, m: map[string]*clientQueue{}} }

func (q *queues) get(id string) *clientQueue {
	q.mu.Lock()
	defer q.mu.Unlock()
	cq, ok := q.m[id]
	if !ok {
		cq = &clientQueue{serial: make(chan struct{}, 1), wakeCh: make(chan struct{}), ended: make(chan struct{})}
		q.m[id] = cq
	}
	return cq
}

// wake marks a client reachable for QueueAwake from now (QM-03): after
// Register, Update, a notification, Send or any response.
func (q *queues) wake(reg *Registration) {
	q.release(reg, q.markAwake(reg))
}

// release lets requests waiting for reg go out, and emits Awake when the
// client was asleep before.
func (q *queues) release(reg *Registration, wasAsleep bool) {
	cq := q.get(reg.ID)
	cq.mu.Lock()
	close(cq.wakeCh)
	cq.wakeCh = make(chan struct{})
	cq.mu.Unlock()
	if wasAsleep && reg.QueueMode {
		q.s.emit(Awake{Registration: reg})
	}
}

// markAwake records that a client is reachable from now without releasing
// waiters yet: Register and Update call it while handling the request, so
// Awake is right at once, and wake (after the reply is sent, GEN-10) then
// lets queued requests go.
func (q *queues) markAwake(reg *Registration) (wasAsleep bool) {
	cq := q.get(reg.ID)
	cq.mu.Lock()
	defer cq.mu.Unlock()
	wasAsleep = q.s.cfg.Now().After(cq.awakeUntil)
	cq.awakeUntil = q.s.cfg.Now().Add(q.s.cfg.QueueAwake)
	return wasAsleep
}

// drop releases waiters of an ended registration.
func (q *queues) drop(id string) { q.end(id, "") }

// handover ends registration id, which a new Register of the same endpoint
// replaced (REG-12), and moves its waiting requests to the replacement next.
// Clients re-register on wake rather than Update when their transport
// session is new (Anjay NoSec, Anjay Lite on any failure, u-blox after PSM:
// client-ecosystem T24); dropping the queue would starve them of every
// queued request. Observations still end (OBS-03).
func (q *queues) handover(id, next string) { q.end(id, next) }

func (q *queues) end(id, next string) {
	q.mu.Lock()
	cq, ok := q.m[id]
	delete(q.m, id)
	q.mu.Unlock()
	if ok {
		cq.mu.Lock()
		cq.dropped = true
		cq.movedTo = next
		close(cq.ended)
		close(cq.wakeCh)
		cq.wakeCh = make(chan struct{})
		cq.mu.Unlock()
	}
}

// Awake reports whether a queue-mode client is currently reachable.
func (s *Server) Awake(ep string) bool {
	awake, _ := s.AwakeChecked(ep)
	return awake
}

// AwakeChecked is Awake for callers that must tell an unreachable client from a
// registration store that fails (see CheckedStore).
func (s *Server) AwakeChecked(ep string) (bool, error) {
	reg, ok, err := s.registrations().ByEndpointChecked(ep)
	if err != nil || !ok {
		return false, err
	}
	if !reg.QueueMode {
		return true, nil
	}
	cq := s.queues.get(reg.ID)
	cq.mu.Lock()
	defer cq.mu.Unlock()
	return !s.cfg.Now().After(cq.awakeUntil), nil
}

// run executes fn for reg. For queue-mode clients it waits until the client
// is awake and serialises requests. fn receives the current registration,
// whose connection may have changed while waiting.
// A request queued for a registration that a re-Register replaced follows
// the replacement (handover).
func (q *queues) run(ctx context.Context, reg *Registration, fn func(context.Context, *Registration) error) error {
	for {
		next, err := q.runOnce(ctx, reg, fn)
		if next == nil {
			return err
		}
		reg = next
	}
}

// registered returns ErrQueueDropped once registration id has ended.
func (q *queues) registered(id string) error {
	_, ok, err := q.s.registrations().ByIDChecked(id)
	if err == nil && !ok {
		return ErrQueueDropped
	}
	return err
}

// runOnce is run for one registration. A non-nil registration means reg was
// replaced before fn ran: retry on it.
func (q *queues) runOnce(ctx context.Context, reg *Registration, fn func(context.Context, *Registration) error) (*Registration, error) {
	if !reg.QueueMode {
		if id, _ := ctx.Value(registrationContextKey{}).(string); id != "" {
			cq := q.get(reg.ID)
			if err := q.registered(id); err != nil {
				return nil, err
			}
			return nil, cq.runBound(ctx, reg, fn)
		}
		return nil, fn(ctx, reg)
	}
	cq := q.get(reg.ID)
	var ended <-chan struct{}
	if id, _ := ctx.Value(registrationContextKey{}).(string); id != "" {
		if err := q.registered(id); err != nil {
			return nil, err
		}
		ended = cq.ended
	}
	select {
	case cq.serial <- struct{}{}:
		defer func() { <-cq.serial }()
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-ended:
		return nil, ErrQueueDropped
	}
	notified := false
	for {
		cq.mu.Lock()
		dropped, awake, ch, moved := cq.dropped, !q.s.cfg.Now().After(cq.awakeUntil), cq.wakeCh, cq.movedTo
		cq.mu.Unlock()
		if dropped {
			if id, _ := ctx.Value(registrationContextKey{}).(string); id != "" {
				return nil, ErrQueueDropped
			}
			if moved == "" {
				return nil, ErrQueueDropped
			}
			if next, ok, err := q.s.registrations().ByIDChecked(moved); err != nil {
				return nil, err
			} else if ok {
				return next, nil
			}
			return nil, ErrQueueDropped
		}
		if awake {
			break
		}
		if q.s.cfg.OnQueued != nil && !notified {
			notified = true
			q.s.cfg.OnQueued(reg) // e.g. send an SMS Registration Update Trigger (T §6.6)
		}
		select {
		case <-ch:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	cur, ok, err := q.s.registrations().ByIDChecked(reg.ID)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrQueueDropped
	}
	if id, _ := ctx.Value(registrationContextKey{}).(string); id != "" {
		err = cq.runBound(ctx, cur, fn)
	} else {
		err = fn(ctx, cur)
	}
	if err == nil {
		q.wake(cur) // a response is a message from the client
	}
	return nil, err
}

func (cq *clientQueue) runBound(ctx context.Context, reg *Registration, fn func(context.Context, *Registration) error) error {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		select {
		case <-cq.ended:
			cancel()
		case <-ctx.Done():
		}
	}()
	defer func() { cancel(); <-done }()
	err := fn(ctx, reg)
	if err != nil {
		select {
		case <-cq.ended:
			return ErrQueueDropped
		default:
		}
	}
	return err
}
