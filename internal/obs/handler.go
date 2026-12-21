// Package obs provides daemon health probes and scrape-time metrics.
package obs

import (
	"context"
	"fmt"
	"net/http"
	"sync/atomic"
)

// Checker optionally verifies dependencies needed for readiness.
type Checker interface{ Check(context.Context) error }

// Handler serves the daemon's observability endpoints.
type Handler struct {
	checker    Checker
	count      func() int
	metrics    bool
	ready      atomic.Bool
	counters   *Counters
	queueDepth func(context.Context) (int, error)
	asyncStats func() (int, uint64)
}

// New starts unready. A nil checker means no dependency check.
func New(checker Checker, count func() int, metrics bool, counters ...*Counters) *Handler {
	h := &Handler{checker: checker, count: count, metrics: metrics}
	if len(counters) > 0 {
		h.counters = counters[0]
	}
	return h
}

// SetReady marks startup complete or shutdown in progress.
func (h *Handler) SetReady(ready bool) { h.ready.Store(ready) }

// SetQueueDepth sets the scrape-time queue source before serving requests.
func (h *Handler) SetQueueDepth(count func(context.Context) (int, error)) { h.queueDepth = count }

// SetAsyncStats sets the scrape-time async source before serving requests.
func (h *Handler) SetAsyncStats(stats func() (int, uint64)) { h.asyncStats = stats }

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	switch r.URL.Path {
	case "/healthz", "/readyz":
	case "/metrics":
		if !h.metrics {
			http.NotFound(w, r)
			return
		}
	default:
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if r.URL.Path == "/readyz" && (!h.ready.Load() || (h.checker != nil && h.checker.Check(r.Context()) != nil)) {
		http.Error(w, "not ready", http.StatusServiceUnavailable)
		return
	}
	if r.URL.Path == "/metrics" {
		var depth int
		if h.queueDepth != nil {
			var err error
			depth, err = h.queueDepth(r.Context())
			if err != nil {
				http.Error(w, "metrics unavailable", http.StatusServiceUnavailable)
				return
			}
		}
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		if h.counters != nil {
			h.counters.write(w)
		}
		if h.count != nil {
			fmt.Fprintf(w, "# HELP lwm2m_registrations Current registrations in the store.\n# TYPE lwm2m_registrations gauge\nlwm2m_registrations %d\n", h.count())
		}
		if h.queueDepth != nil {
			fmt.Fprintf(w, "# HELP lwm2m_operation_queue_depth Operations awaiting dispatch.\n# TYPE lwm2m_operation_queue_depth gauge\nlwm2m_operation_queue_depth %d\n", depth)
		}
		if h.asyncStats != nil {
			pending, rejected := h.asyncStats()
			fmt.Fprintf(w, "# HELP lwm2m_async_inflight Asynchronous downlinks in flight.\n# TYPE lwm2m_async_inflight gauge\nlwm2m_async_inflight %d\n", pending)
			fmt.Fprintf(w, "# HELP lwm2m_async_rejections_total Asynchronous downlinks rejected at the limit.\n# TYPE lwm2m_async_rejections_total counter\nlwm2m_async_rejections_total %d\n", rejected)
		}
		return
	}
	w.Write([]byte("ok\n"))
}
