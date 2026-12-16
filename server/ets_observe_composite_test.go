package server_test

import (
	"bytes"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/codec/senml"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

// ETS 1.1-int-305.
// Proves: OBS-05, OBS-02
func TestETSInt305CancelObserveComposite(t *testing.T) {
	h := newHarness(t)
	c := h.registered("ets-305")
	paths := []lwm2m.Path{p("/1/0/1"), p("/3/0/9")}
	want := []lwm2m.Node{lwm2m.ValueNode(paths[0], lwm2m.Integer(86400)), lwm2m.ValueNode(paths[1], lwm2m.Integer(100))}
	ob, response, err := h.srv.ObserveComposite(h.ctx, "ets-305", paths, server.CompositeOptions{})
	mustResp(t, response, err, "2.05")
	if ob == nil || response.DecodeErr != nil || !lwm2m.NodesEqual(response.Nodes, want) {
		t.Fatalf("initial response: %+v", response)
	}
	first, ok := c.LastRequest()
	if !ok || first.Code != server.CodeFETCH || first.Path != "/" || first.Observe == nil || *first.Observe != 0 {
		t.Fatalf("observe request: %+v", first)
	}
	gotPaths, err := senml.CBOR.DecodePaths(first.Body)
	if err != nil || !slices.Equal(gotPaths, paths) {
		t.Fatalf("observe paths: %v, %v", gotPaths, err)
	}
	result, err := c.Notify(h.ctx, first.Token)
	if err != nil || result != testclient.NotifyAcked {
		t.Fatalf("notification: %v %v", result, err)
	}
	notification(t, h, ob)
	response, err = h.srv.CancelObservation(h.ctx, ob, true)
	mustResp(t, response, err, "2.05")
	if response.DecodeErr != nil || !lwm2m.NodesEqual(response.Nodes, want) {
		t.Fatalf("cancel response: %+v", response)
	}
	cancel, ok := c.LastRequest()
	if !ok || cancel.Code != server.CodeFETCH || cancel.Path != "/" || cancel.Observe == nil || *cancel.Observe != 1 || !bytes.Equal(first.Body, cancel.Body) || !bytes.Equal(first.Token, cancel.Token) {
		t.Fatalf("cancel request: %+v", cancel)
	}
	if c.Observers() != 0 || len(h.srv.Observations("ets-305")) != 0 {
		t.Fatal("observation remained active")
	}
	result, err = c.Notify(h.ctx, first.Token)
	if err != nil || result != testclient.NotifyReset {
		t.Fatalf("late notification: %v %v", result, err)
	}
	if _, ok := waitNotification(h, ob, 300*time.Millisecond); ok {
		t.Fatal("late notification reached event stream")
	}
}

func TestObserveCompositeConcurrentChangesAndPmax(t *testing.T) {
	h := newHarness(t)
	c := h.registered("composite-race")
	c.Set(p("/1/0/3"), lwm2m.Integer(1))
	paths := []lwm2m.Path{p("/1/0/1"), p("/3/0/9")}
	ob, response, err := h.srv.ObserveComposite(h.ctx, "composite-race", paths, server.CompositeOptions{})
	mustResp(t, response, err, "2.05")
	c.SetOffline(true)
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			until := time.Now().Add(1300 * time.Millisecond)
			for j := 0; time.Now().Before(until); j++ {
				c.Set(paths[1], lwm2m.Integer(int64(i+j)))
			}
		}(i)
	}
	wg.Wait()
	c.SetOffline(false)
	if _, ok := waitNotification(h, ob, 3*time.Second); !ok {
		t.Fatal("no periodic notification after concurrent changes")
	}
	response, err = h.srv.CancelObservation(h.ctx, ob, true)
	mustResp(t, response, err, "2.05")
}

// ETS 1.1-int-310.
// Proves: OBS-05, DM-07, ATT-04
func TestETSInt310ObserveCompositeAttributeChange(t *testing.T) {
	h := newHarness(t)
	c := h.registered("ets-310")
	c.Set(p("/1/0/3"), lwm2m.Integer(30))
	paths := []lwm2m.Path{p("/1/0/3"), p("/3/0")}
	ob, response, err := h.srv.ObserveComposite(h.ctx, "ets-310", paths, server.CompositeOptions{})
	mustResp(t, response, err, "2.05")
	want := append(c.Nodes(paths[0]), c.Nodes(paths[1])...)
	if ob == nil || response.DecodeErr != nil || !lwm2m.NodesEqual(response.Nodes, want) {
		t.Fatalf("initial response: %+v", response)
	}
	req, ok := c.LastRequest()
	if !ok || req.Code != server.CodeFETCH || req.Observe == nil || *req.Observe != 0 {
		t.Fatalf("observe request: %+v", req)
	}
	gotPaths, err := senml.CBOR.DecodePaths(req.Body)
	if err != nil || !slices.Equal(gotPaths, paths) {
		t.Fatalf("observe paths: %v, %v", gotPaths, err)
	}
	result, err := c.Notify(h.ctx, req.Token)
	if err != nil || result != testclient.NotifyAcked {
		t.Fatalf("notification: %v %v", result, err)
	}
	notification(t, h, ob)
	response, err = h.srv.WriteAttributes(h.ctx, "ets-310", p("/3"), []string{"pmax=5"})
	mustResp(t, response, err, "2.04")
	req, ok = c.LastRequest()
	if !ok || req.Code != codes.PUT || req.Path != "/3" || !slices.Equal(req.Queries, []string{"pmax=5"}) {
		t.Fatalf("write attributes request: %+v", req)
	}
	start := time.Now()
	for i := 0; i < 2; i++ {
		n, ok := waitNotification(h, ob, 7*time.Second)
		if !ok {
			t.Fatal("no periodic composite notification after pmax change")
		}
		if n.Response.DecodeErr != nil || !lwm2m.NodesEqual(n.Response.Nodes, want) {
			t.Fatalf("notification content: %+v", n.Response)
		}
		elapsed := time.Since(start)
		if elapsed < 4500*time.Millisecond || elapsed > 7*time.Second {
			t.Fatalf("pmax interval %v", elapsed)
		}
		start = time.Now()
	}
}
