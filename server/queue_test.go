package server_test

import (
	"context"
	"errors"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/link"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

// slowPeer answers every request after a delay and records how many
// requests were in flight at once.
type slowPeer struct {
	inFlight, max atomic.Int32
}

func (p *slowPeer) Exchange(ctx context.Context, req *server.Message) (*server.Message, error) {
	n := p.inFlight.Add(1)
	defer p.inFlight.Add(-1)
	for {
		m := p.max.Load()
		if n <= m || p.max.CompareAndSwap(m, n) {
			break
		}
	}
	time.Sleep(30 * time.Millisecond)
	return &server.Message{Code: codes.Content}, nil
}
func (p *slowPeer) Identity() server.Identity {
	return server.Identity{Mode: server.ModeNoSec, Addr: "fake"}
}
func (p *slowPeer) RemoteAddr() net.Addr { return &net.UDPAddr{} }
func (p *slowPeer) Binding() string      { return "U" }

// Proves: QM-02
// Requests held for a queue-mode client are sent one at a time once it
// wakes (NSTART=1, T §6.5): the transport never sees two in flight. A
// non-queue client is not serialised by the queue.
func TestQueueSerialisesRequests(t *testing.T) {
	for _, queue := range []bool{true, false} {
		h := newHarness(t)
		peer := &slowPeer{}
		reg := &server.Registration{ID: "q1", Endpoint: "ser", Version: "1.1", QueueMode: queue,
			Objects:      []link.Object{{ID: 3, Instances: []uint16{0}}},
			RegisteredAt: h.clock.Now(), LastUpdate: h.clock.Now()}
		server.SetPeer(reg, peer)
		h.srv.Store().Add(reg)
		if queue {
			h.clock.Add(time.Hour) // asleep: requests are held
		}
		var wg sync.WaitGroup
		for i := 0; i < 6; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if _, err := h.srv.Read(h.ctx, "ser", p("/3/0/0"), server.ReadOptions{}); err != nil {
					t.Error(err)
				}
			}()
		}
		if queue {
			time.Sleep(50 * time.Millisecond)
			if peer.max.Load() != 0 {
				t.Fatal("request sent to a sleeping client")
			}
			h.srv.Wake("ser")
		}
		wg.Wait()
		if queue && peer.max.Load() != 1 {
			t.Fatalf("queue mode: %d requests in flight, want 1", peer.max.Load())
		}
		if !queue && peer.max.Load() < 2 {
			t.Fatalf("non-queue client serialised (max %d)", peer.max.Load())
		}
	}
}

func TestQueueSerialWaitHonoursDeadline(t *testing.T) {
	queued := make(chan struct{}, 1)
	h := newHarness(t, func(c *server.Config) {
		c.OnQueued = func(*server.Registration) { queued <- struct{}{} }
	})
	reg := &server.Registration{ID: "deadline", Endpoint: "deadline", QueueMode: true,
		Objects: []link.Object{{ID: 3, Instances: []uint16{0}}}}
	server.SetPeer(reg, &slowPeer{})
	h.srv.Store().Add(reg)
	h.clock.Add(time.Hour)
	first := make(chan error, 1)
	go func() {
		_, err := h.srv.Read(h.ctx, "deadline", p("/3/0/0"), server.ReadOptions{})
		first <- err
	}()
	defer h.srv.Wake("deadline")
	select {
	case <-queued:
	case <-time.After(5 * time.Second):
		t.Fatal("first request was not queued")
	}

	ctx, cancel := context.WithTimeout(h.ctx, 100*time.Millisecond)
	defer cancel()
	second := make(chan error, 1)
	go func() {
		_, err := h.srv.Read(ctx, "deadline", p("/3/0/0"), server.ReadOptions{})
		second <- err
	}()
	select {
	case err := <-second:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("second request: got %v, want deadline exceeded", err)
		}
	case <-time.After(time.Second):
		t.Fatal("second request did not return after its deadline while first remained queued")
	}
	select {
	case err := <-first:
		t.Fatalf("first request finished before wake: %v", err)
	default:
	}
	h.srv.Wake("deadline")
	select {
	case err := <-first:
		if err != nil {
			t.Fatalf("first request after wake: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("first request did not finish after wake")
	}
}

// TestAwakeImmediatelyAfterRegister: a queue-mode client is reported awake
// as soon as its Register has been handled, not only once post-reply
// actions ran (regression: a CI-only race in leshanapi's TestQueueModeBlocks).
func TestAwakeImmediatelyAfterRegister(t *testing.T) {
	h := newHarness(t)
	reg := &server.Registration{ID: "aw", Endpoint: "aw", QueueMode: true}
	wasAsleep := h.srv.MarkAwake(reg)
	if !wasAsleep {
		t.Fatal("a new client must count as asleep before its first message")
	}
	h.srv.Store().Add(reg)
	if !h.srv.Awake("aw") {
		t.Fatal("not awake right after markAwake")
	}
}
