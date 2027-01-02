package operations

import (
	"context"
	"errors"

	"github.com/fiumaralabs/lwm2m/server"
)

// Recoverer optionally enumerates durable work left by a previous executor.
type Recoverer interface {
	Unfinished(context.Context) ([]Operation, error)
}

var ErrRecoveryUnsupported = errors.New("operations: store does not support recovery")
var ErrClosed = errors.New("operations: executor closed")

// QueueDepth returns the number of operations waiting to be dispatched.
func (e *Executor) QueueDepth(ctx context.Context) (int, error) {
	r, ok := e.st.(Recoverer)
	if !ok {
		return 0, ErrRecoveryUnsupported
	}
	rows, err := r.Unfinished(ctx)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, o := range rows {
		if o.Status == Queued {
			n++
		}
	}
	return n, nil
}

// Close cancels delivery, stops scheduling and waits for all delivery workers.
func (e *Executor) Close() error {
	e.mu.Lock()
	e.closed = true
	e.cancel()
	for k, r := range e.retries {
		r.timer.Stop()
		delete(e.retries, k)
	}
	for key, t := range e.timers {
		t.Stop()
		delete(e.timers, key)
	}
	e.mu.Unlock()
	e.wg.Wait()
	e.mu.Lock()
	defer e.mu.Unlock()
	if n := len(e.waiting); n > 0 {
		e.logger.Error("operation results lost at shutdown: the store did not take them; the operations end as timeout after a restart", "results", n)
		clear(e.waiting)
	}
	return nil
}

// Start reconciles unfinished work before enabling recovered FIFO delivery.
// Sent work is never resent: its outcome is unknowable after a restart.
func (e *Executor) Start(ctx context.Context) error {
	e.mu.Lock()
	closed := e.closed
	e.mu.Unlock()
	if closed {
		return ErrClosed
	}
	r, ok := e.st.(Recoverer)
	if !ok {
		return ErrRecoveryUnsupported
	}
	rows, err := r.Unfinished(ctx)
	if err != nil {
		e.logger.Error("operation recovery failed", "error", err)
		return err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return ErrClosed
	}
	keys := map[deviceKey]bool{}

	var result error
	for _, o := range rows {
		k := deviceKey{o.Tenant, o.Device}
		keys[k] = true
		if _, ok := e.devices[k]; !ok {
			e.devices[k] = false
		}
		c := Change{At: e.now()}
		switch {
		case o.Status == Sent:
			c.Status = Timeout
			c.Error = &Error{Code: "timeout", Message: "executor restarted before delivery completed"}
		case o.Status != Queued:
			continue
		case !e.now().Before(o.ExpiresAt):
			c.Status = Expired
		case o.WhenOffline == "reject":
			reg, ok, err := server.Checked(e.srv.Store()).ByEndpointChecked(o.Device)
			if err != nil {
				return errors.Join(result, err)
			}
			if ok {
				e.sessions[[2]string{o.Tenant, o.ID}] = reg.ID
			} else {
				c.Status = Dropped
				c.Error = &Error{Code: "queue_dropped", Message: server.ErrQueueDropped.Error()}
			}
		}
		if c.Status != "" {
			if err := e.update(ctx, o, o.Status, c); err != nil {
				result = errors.Join(result, err)
				if o.Status == Sent {
					e.unsureLocked(k, o.ID, &unsureOperation{claimed: true, reason: c.Error.Message})
				}
				e.retryLocked(k)
			} else {
				e.stopTimer(o.Tenant, o.ID)
			}
			continue
		}
		e.expireLaterLocked(k, o)
	}
	for k := range keys {
		result = errors.Join(result, e.kickLocked(k))
	}
	return result
}

func (e *Executor) update(ctx context.Context, o Operation, from Status, c Change) error {
	err := e.st.Update(ctx, o.Tenant, o.ID, from, c)
	switch {
	case err == nil:
		e.report(o, c)
	case !errors.Is(err, ErrTransition):
		e.storeFailedLocked("update to "+string(c.Status), deviceKey{o.Tenant, o.Device}, err)
	default:
		e.logger.Error("operation update failed", "tenant", o.Tenant, "operation", o.ID, "status", c.Status, "error", err)
	}
	return err
}

// report requires mu, so callbacks never run concurrently.
func (e *Executor) report(o Operation, c Change) {
	if c.Status == Queued || c.Status == Sent {
		return
	}
	if e.onTerminal != nil {
		e.onTerminal(o.Type, c.Status)
	}
	if e.onTerminalDuration != nil {
		e.onTerminalDuration(o.Type, c.Status, c.At.Sub(o.CreatedAt))
	}
}
