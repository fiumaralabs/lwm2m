package server_test

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/internal/obs"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/testclient"
)

func TestAsyncMetrics(t *testing.T) {
	h := newHarness(t, func(c *server.Config) { c.AsyncLimit = 2 })
	c := h.device(testclient.Config{Endpoint: "async-metrics"})
	mustCode(mustRegister(h, c))
	metrics := obs.New(nil, nil, true)
	metrics.SetAsyncStats(h.srv.AsyncStats)
	check := func(inflight int, rejected uint64) {
		t.Helper()
		w := httptest.NewRecorder()
		metrics.ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
		for _, want := range []string{
			"# HELP lwm2m_async_inflight ", "# TYPE lwm2m_async_inflight gauge\n",
			fmt.Sprintf("lwm2m_async_inflight %d\n", inflight),
			"# HELP lwm2m_async_rejections_total ", "# TYPE lwm2m_async_rejections_total counter\n",
			fmt.Sprintf("lwm2m_async_rejections_total %d\n", rejected),
		} {
			if !strings.Contains(w.Body.String(), want) {
				t.Errorf("missing %q in %s", want, w.Body.String())
			}
		}
	}
	check(0, 0)
	release := make(chan struct{})
	defer close(release)
	var results []<-chan server.AsyncResult
	for i := 0; i < 2; i++ {
		r, err := h.srv.Async(h.ctx, "async-metrics", func(context.Context) (*server.Response, error) { <-release; return nil, nil })
		if err != nil {
			t.Fatal(err)
		}
		results = append(results, r)
	}
	check(2, 0)
	if _, err := h.srv.Async(h.ctx, "async-metrics", func(context.Context) (*server.Response, error) { return nil, nil }); !errors.Is(err, server.ErrAsyncFull) {
		t.Fatalf("expected ErrAsyncFull, got %v", err)
	}
	check(2, 1)
	for range results {
		release <- struct{}{}
	}
	for _, r := range results {
		<-r
	}
	check(0, 1)
}

func TestAsyncQueuedReadWake(t *testing.T) {
	queued := make(chan struct{}, 1)
	h := newHarness(t, func(c *server.Config) {
		c.AsyncLimit = 1
		c.OnQueued = func(*server.Registration) { queued <- struct{}{} }
	})
	c := h.device(testclient.Config{Endpoint: "async", Queue: true})
	mustCode(mustRegister(h, c))
	h.clock.Add(120 * time.Second)
	result, err := h.srv.Async(h.ctx, "async", func(ctx context.Context) (*server.Response, error) {
		return h.srv.Read(ctx, "async", p("/3/0/0"), server.ReadOptions{})
	})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-queued:
	case <-time.After(5 * time.Second):
		t.Fatal("not queued")
	}
	if _, err := h.srv.Async(h.ctx, "async", func(context.Context) (*server.Response, error) { return nil, nil }); err != nil {
		var limit *server.AsyncLimitError
		if !errors.Is(err, server.ErrAsyncFull) || !errors.As(err, &limit) || limit.Limit != 1 {
			t.Fatalf("capacity: %v", err)
		}
	} else {
		t.Fatal("expected capacity error")
	}
	h.srv.Wake("async")
	select {
	case got, ok := <-result:
		if !ok || got.Err != nil || got.Response == nil || !got.Response.Success() {
			t.Fatalf("result: %+v, open %v", got, ok)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no result")
	}
	if _, ok := <-result; ok {
		t.Fatal("more than one result")
	}
}
