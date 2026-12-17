package server_test

import (
	"slices"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

// TestETSQueueModeRegistrationAndDeferredWrite exercises the server side of
// ETS 1.1-int-108 and int-109 with a simulated client over loopback UDP.
func TestETSQueueModeRegistrationAndDeferredWrite(t *testing.T) {
	queued := make(chan struct{}, 1)
	h := newHarness(t, func(cfg *server.Config) {
		cfg.OnQueued = func(*server.Registration) { queued <- struct{}{} }
	})
	c := h.device(testclient.Config{Endpoint: "ets-queue", Version: "1.1", Binding: "U", Queue: true})
	query := c.RegisterQuery()
	if !slices.Contains(query, "b=U") || !slices.Contains(query, "Q") {
		t.Fatalf("registration query = %v, want b=U and Q", query)
	}
	r, err := c.Register(h.ctx)
	mustCode(t, r, err, "2.01")
	reg, ok := h.srv.Store().ByEndpoint("ets-queue")
	if !ok || !reg.QueueMode || reg.Binding != "U" || !h.srv.Awake("ets-queue") {
		t.Fatalf("queue registration = %+v, exists = %v", reg, ok)
	}
	h.clock.Add(120 * time.Second)
	if h.srv.Awake("ets-queue") {
		t.Fatal("client still awake after MAX_TRANSMIT_WAIT")
	}
	type result struct {
		response *server.Response
		err      error
	}
	done := make(chan result, 1)
	path := p("/1/0/1")
	go func() {
		response, err := h.srv.Write(h.ctx, "ets-queue", path, []lwm2m.Node{lwm2m.ValueNode(path, lwm2m.Integer(240))}, server.WriteOptions{})
		done <- result{response, err}
	}()
	select {
	case <-queued:
	case got := <-done:
		t.Fatalf("write finished before update: %+v", got)
	case <-time.After(5 * time.Second):
		t.Fatal("write did not enter queue")
	}
	select {
	case got := <-done:
		t.Fatalf("write finished before update: %+v", got)
	case <-time.After(200 * time.Millisecond):
	}
	if requests := c.Requests(); len(requests) != 0 {
		t.Fatalf("downlink before update: %+v", requests)
	}
	r, err = c.Update(h.ctx, nil, nil)
	mustCode(t, r, err, "2.04")
	select {
	case got := <-done:
		mustResp(t, got.response, got.err, "2.04")
	case <-time.After(5 * time.Second):
		t.Fatal("queued write not delivered after update")
	}
	requests := c.Requests()
	writes := 0
	for _, req := range requests {
		if req.Code == codes.PUT {
			writes++
			if req.Path != "/1/0/1" || string(req.Body) != "240" {
				t.Fatalf("unexpected write = %+v", req)
			}
		}
	}
	if writes != 1 {
		t.Fatalf("delivered requests = %+v, want one write", requests)
	}
	if got, ok := c.Get(path); !ok || !got.Equal(lwm2m.Integer(240)) {
		t.Fatalf("lifetime after write = %v, exists = %v", got, ok)
	}
}
