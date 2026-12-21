package server_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/testclient"
)

func TestAsyncQueuedTermination(t *testing.T) {
	for _, mode := range []string{"deadline", "cancel", "remove", "handover", "close"} {
		t.Run(mode, func(t *testing.T) {
			queued := make(chan struct{}, 1)
			h := newHarness(t, func(c *server.Config) { c.OnQueued = func(*server.Registration) { queued <- struct{}{} } })
			c := h.device(testclient.Config{Endpoint: "end", Queue: true})
			mustCode(mustRegister(h, c))
			h.clock.Add(120 * time.Second)
			ctx, cancel := context.WithCancel(h.ctx)
			if mode == "deadline" {
				cancel()
				ctx, cancel = context.WithTimeout(h.ctx, 500*time.Millisecond)
			}
			defer cancel()
			result, err := h.srv.Async(ctx, "end", func(ctx context.Context) (*server.Response, error) {
				return h.srv.Read(ctx, "end", p("/3/0/0"), server.ReadOptions{})
			})
			if err != nil {
				t.Fatal(err)
			}
			select {
			case <-queued:
			case <-time.After(5 * time.Second):
				t.Fatal("not queued")
			}
			var want error
			switch mode {
			case "deadline":
				want = context.DeadlineExceeded
			case "cancel":
				want = context.Canceled
				cancel()
			case "remove":
				want = server.ErrQueueDropped
				if !h.srv.RemoveRegistration("end") {
					t.Fatal("remove")
				}
			case "handover":
				want = server.ErrQueueDropped
				replacement := h.device(testclient.Config{Endpoint: "end", Queue: true})
				mustCode(mustRegister(h, replacement))
			case "close":
				want = context.Canceled
				if err := h.srv.Close(); err != nil {
					t.Fatal(err)
				}
			}
			select {
			case got, ok := <-result:
				if !ok || !errors.Is(got.Err, want) {
					t.Fatalf("result %+v, open %v, want %v", got, ok, want)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("no result")
			}
			if _, ok := <-result; ok {
				t.Fatal("more than one result")
			}
			done := make(chan struct{})
			go func() { _ = h.srv.Close(); close(done) }()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("Close did not join workers")
			}
		})
	}
}
