package server_test

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/testclient"
)

type asyncBlockingPeer struct{ started chan struct{} }

func (p *asyncBlockingPeer) Exchange(ctx context.Context, _ *server.Message) (*server.Message, error) {
	close(p.started)
	<-ctx.Done()
	return nil, ctx.Err()
}
func (*asyncBlockingPeer) Identity() server.Identity { return server.Identity{} }
func (*asyncBlockingPeer) RemoteAddr() net.Addr      { return &net.UDPAddr{} }
func (*asyncBlockingPeer) Binding() string           { return "U" }

func TestAsyncNonQueueInflightRegistrationEnd(t *testing.T) {
	for _, mode := range []string{"remove", "handover"} {
		t.Run(mode, func(t *testing.T) {
			h := newHarness(t)
			peer := &asyncBlockingPeer{started: make(chan struct{})}
			reg := &server.Registration{ID: "inflight", Endpoint: "inflight"}
			server.SetPeer(reg, peer)
			h.srv.Store().Add(reg)
			ctx, cancel := context.WithCancel(h.ctx)
			defer cancel()
			result, err := h.srv.Async(ctx, "inflight", func(ctx context.Context) (*server.Response, error) {
				return h.srv.Read(ctx, "inflight", p("/3/0/0"), server.ReadOptions{})
			})
			if err != nil {
				t.Fatal(err)
			}
			select {
			case <-peer.started:
			case <-time.After(5 * time.Second):
				t.Fatal("exchange did not start")
			}
			if mode == "remove" {
				if !h.srv.RemoveRegistration("inflight") {
					t.Fatal("remove failed")
				}
			} else {
				replacement := h.device(testclient.Config{Endpoint: "inflight"})
				mustCode(mustRegister(h, replacement))
			}
			select {
			case got, ok := <-result:
				if !ok || !errors.Is(got.Err, server.ErrQueueDropped) {
					t.Fatalf("result %+v, open %v; want ErrQueueDropped", got, ok)
				}
			case <-time.After(time.Second):
				t.Fatal("in-flight exchange did not end")
			}
			if _, ok := <-result; ok {
				t.Fatal("more than one result")
			}
		})
	}
}

func TestAsyncInflightDropCancels(t *testing.T) {
	h := newHarness(t)
	peer := &asyncBlockingPeer{started: make(chan struct{})}
	reg := &server.Registration{ID: "inflight", Endpoint: "inflight", QueueMode: true}
	server.SetPeer(reg, peer)
	h.srv.Store().Add(reg)
	h.srv.Wake("inflight")
	result, err := h.srv.Async(h.ctx, "inflight", func(ctx context.Context) (*server.Response, error) {
		return h.srv.Read(ctx, "inflight", p("/3/0/0"), server.ReadOptions{})
	})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-peer.started:
	case <-time.After(5 * time.Second):
		t.Fatal("not sent")
	}
	if !h.srv.RemoveRegistration("inflight") {
		t.Fatal("remove")
	}
	select {
	case got := <-result:
		if !errors.Is(got.Err, server.ErrQueueDropped) {
			t.Fatalf("got %v", got.Err)
		}
	case <-time.After(time.Second):
		t.Fatal("in-flight exchange did not end")
	}
}
