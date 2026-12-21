package server_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/testclient"
)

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
