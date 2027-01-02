package operations

import (
	"context"
	"errors"
	"math/rand/v2"
	"time"

	"github.com/fiumaralabs/lwm2m/server"
)

const (
	retryDelay       = 50 * time.Millisecond
	maxRetryDelay    = 2 * time.Second
	maxUnsurePoll    = time.Minute
	unsureCreateTime = time.Hour
	outageLogEvery   = 30 * time.Second
	maxWaitPoll      = 25 * time.Millisecond
)

// logLimit lets one line through per outageLogEvery.
type logLimit struct{ next time.Time }

func (l *logLimit) allow(now time.Time) bool {
	if now.Before(l.next) {
		return false
	}
	l.next = now.Add(outageLogEvery)
	return true
}

// resultWaits notes a result that the store did not take, and logs all of them
// together: with many waiting, a line per attempt would fill the disk.
func (e *Executor) resultWaits(o Operation, err error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	now, key := e.now(), [2]string{o.Tenant, o.ID}
	if _, ok := e.waiting[key]; !ok {
		e.waiting[key] = now
	}
	if !e.waitingLog.allow(now) {
		return
	}
	oldest := now
	for _, since := range e.waiting {
		if since.Before(oldest) {
			oldest = since
		}
	}
	e.logger.Error("operation results wait for the store", "results", len(e.waiting), "oldest", now.Sub(oldest).Round(time.Second), "error", err)
}

// storeFailed logs failed store calls of all devices together, for the same
// reason.
func (e *Executor) storeFailed(call string, k deviceKey, err error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.failures++
	if e.closed() || !e.failureLog.allow(e.now()) {
		return
	}
	e.logger.Error("store failed for operations", "call", call, "tenant", k.tenant, "device", k.device, "failures", e.failures, "retrying", len(e.retries), "error", err)
	e.failures = 0
}

// unsureOperation is an operation with a change that the store did not
// confirm. The change can have been made, or be made later.
type unsureOperation struct {
	// A create: the operation is looked for until then, ever less often.
	until time.Time
	poll  time.Duration

	// Queued to sent: if it was made, the operation ends as timeout.
	claimed bool
	reason  string
}

func (d *device) unsureLocked(id string, u *unsureOperation) {
	// A retried create fails for an operation that is already stored. That must
	// not hide that it can be stored as sent: nothing else would end it.
	if old := d.unsure[id]; old != nil && old.claimed {
		return
	}
	if d.unsure == nil {
		d.unsure = make(map[string]*unsureOperation)
	}
	d.unsure[id] = u
}

// forgetLocked drops creates that never showed up. If one still does, the
// device's next message finds it.
func (e *Executor) forgetLocked(d *device) {
	for id, u := range d.unsure {
		if !u.claimed && e.now().After(u.until) {
			delete(d.unsure, id)
			d.stopTimer(id)
		}
	}
}

// resolveLocked compares the unconfirmed changes of a device with its queued
// operations.
func (e *Executor) resolveLocked(d *device, pending []Operation) {
	queued := make(map[string]bool, len(pending))
	for _, o := range pending {
		queued[o.ID] = true
	}
	for id, u := range d.unsure {
		switch {
		case !u.claimed && queued[id]:
			delete(d.unsure, id)
		case !u.claimed:
			e.plan(d, u.poll, false)
			u.poll = min(2*u.poll, maxUnsurePoll)
		case !queued[id]:
			o, err := e.st.Get(e.ctx, d.tenant, id)
			if err != nil || o.Status == Queued {
				if err != nil {
					e.storeFailed("get", d.deviceKey, err)
				}
				e.retryLocked(d)
				continue
			}
			delete(d.unsure, id)
			if o.Status == Sent {
				e.wg.Add(1)
				go func() {
					defer e.wg.Done()
					e.finish(d, o, Change{Status: Timeout, At: e.now(), Error: &Error{Code: "timeout", Message: u.reason}})
				}()
			}
		}
	}
}

// expireLaterLocked expires a queued operation at the end of its TTL. It does
// so like a retry, because many can expire at once.
func (e *Executor) expireLaterLocked(d *device, o Operation) {
	if o.TTLSeconds == 0 {
		return
	}
	if t := d.timers[o.ID]; t != nil {
		t.Stop()
	}
	if d.timers == nil {
		d.timers = make(map[string]*time.Timer)
	}
	d.timers[o.ID] = time.AfterFunc(max(0, o.ExpiresAt.Sub(e.now())), func() { e.plan(d, 0, false) })
}

// record updates the device state from a successful result. It tries once: a
// later attempt could replace a newer value.
func (e *Executor) record(o Operation, c Change) {
	if e.state == nil || c.Status != Succeeded || e.ctx.Err() != nil {
		return
	}
	o.Status, o.Result, o.CompletedAt = c.Status, c.Result, &c.At
	if err := e.state.Record(o); err != nil {
		e.logger.Error("record device state", "error", err)
	}
}

// finish stores the end of a sent operation. The result exists only here, so
// it tries until the store takes it or the executor closes; the next Start
// then ends the operation. It must not hold the lock of the device while it
// waits for the store.
func (e *Executor) finish(d *device, o Operation, c Change) {
	for delay := retryDelay; e.ctx.Err() == nil; delay = min(2*delay, maxRetryDelay) {
		err := e.st.Update(context.Background(), o.Tenant, o.ID, Sent, c)
		if delay > retryDelay && errors.Is(err, ErrTransition) {
			err = nil // An earlier attempt was stored without an answer.
		}
		if err == nil || errors.Is(err, ErrTransition) {
			if err != nil {
				e.logger.Error("operation update failed", "tenant", o.Tenant, "operation", o.ID, "status", c.Status, "error", err)
			}
			e.mu.Lock()
			delete(e.waiting, [2]string{o.Tenant, o.ID})
			e.mu.Unlock()
			if err == nil {
				e.report(o, c)
			}
			e.kick(d)
			return
		}
		e.resultWaits(o, err)
		d.mu.Lock()
		e.retryLocked(d) // The device's next operation does not wait for this one.
		d.mu.Unlock()
		select {
		case <-e.ctx.Done():
		case <-time.After(jitter(delay)):
		}
	}
}

// retry is the planned next attempt for the operations of a device.
type retry struct {
	timer  *time.Timer
	at     time.Time
	failed bool // after a failure, not for an expiry or an unconfirmed create
}

// retryLocked tries the operations of a device again after a failure, each time
// later until an attempt succeeds.
func (e *Executor) retryLocked(d *device) {
	if e.retrying(d.deviceKey) {
		return // Also if the device sent something in between, which failed too.
	}
	delay := min(max(2*d.delay, retryDelay), maxRetryDelay)
	if e.plan(d, jitter(delay), true) {
		d.delay = delay
	}
}

// retrying reports whether a retry after a failure is planned.
func (e *Executor) retrying(k deviceKey) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	r := e.retries[k]
	return r != nil && r.failed
}

// jitter spreads the devices that failed together.
func jitter(d time.Duration) time.Duration { return d/2 + rand.N(d/2) }

// retryLookupLocked handles a failed registration lookup: the device can be
// connected, so nothing else may come to send its operations.
func (e *Executor) retryLookupLocked(d *device, err error) {
	e.storeFailed("registration", d.deviceKey, err)
	e.retryLocked(d)
}

// plan keeps one retry per device, the earliest. It reports whether that
// is the new one.
func (e *Executor) plan(d *device, delay time.Duration, failed bool) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed() {
		return false
	}
	at := time.Now().Add(delay)
	// A retry that has started looks at the operations after this.
	if r := e.retries[d.deviceKey]; r != nil && (!at.Before(r.at) || !r.timer.Stop()) {
		return false
	}
	e.retries[d.deviceKey] = &retry{at: at, failed: failed, timer: time.AfterFunc(delay, func() { e.retry(d) })}
	return true
}

// retry first checks that the stores answer, for a few devices at a time and
// without the lock of the device: during an outage each call takes until its
// time limit, and API requests for the device must not wait for that.
func (e *Executor) retry(d *device) {
	e.mu.Lock()
	if e.closed() {
		e.mu.Unlock()
		return
	}
	e.wg.Add(1)
	e.mu.Unlock()
	defer e.wg.Done()
	err := e.probe(d.deviceKey)
	d.mu.Lock()
	defer d.mu.Unlock()
	e.mu.Lock()
	delete(e.retries, d.deviceKey)
	e.mu.Unlock()
	if err != nil {
		e.retryLocked(d)
		e.storeFailed("retry", d.deviceKey, err)
		return
	}
	_ = e.kickLocked(d)
}

func (e *Executor) probe(k deviceKey) error {
	select {
	case e.probes <- struct{}{}:
		defer func() { <-e.probes }()
	case <-e.ctx.Done():
		return e.ctx.Err()
	}
	pending, err := e.st.Pending(e.ctx, k.tenant, k.device)
	if err == nil && len(pending) > 0 {
		_, _, err = server.Checked(e.srv.Store()).ByEndpointChecked(k.device)
	}
	return err
}
