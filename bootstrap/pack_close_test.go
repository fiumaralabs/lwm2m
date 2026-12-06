package bootstrap

import (
	"sync"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

func TestCloseDrainsBootstrapPack(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	h := newHarness(t, func(cfg *Config) { cfg.OnSession = func(Result) { close(entered); <-release } })
	h.put("ep", c1("coap://s.example.com", "id", "key"))
	c := h.client("ep", testclient.Config{Version: "1.2"})
	requestDone := make(chan struct{})
	go func() { defer close(requestDone); _, _ = c.PackRequest(h.ctx, []string{"ep=ep", "acc=</0/1>"}, nil) }()
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	defer func() { unblock(); <-requestDone }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("Pack callback not reached")
	}
	closed := make(chan error, 1)
	go func() { closed <- h.bs.Close() }()
	deadline := time.After(5 * time.Second)
	for {
		h.bs.mu.Lock()
		closing := h.bs.closed
		h.bs.mu.Unlock()
		if closing {
			break
		}
		select {
		case <-deadline:
			t.Fatal("Close did not start")
		default:
			time.Sleep(time.Millisecond)
		}
	}
	select {
	case err := <-closed:
		t.Fatalf("Close returned during Pack callback: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	secondClosed := make(chan error, 1)
	go func() { secondClosed <- h.bs.Close() }()
	select {
	case err := <-secondClosed:
		t.Fatalf("concurrent Close returned during Pack callback: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	response, _ := h.bs.HandleUplink(&fakePeer{}, &server.Message{Code: codes.GET, Path: "/bspack", Query: []string{"ep=ep"}})
	if response.Code != codes.ServiceUnavailable {
		t.Errorf("new Pack returned %v, want ServiceUnavailable", response.Code)
	}
	unblock()
	select {
	case err := <-closed:
		if err != nil {
			t.Errorf("Close: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not drain")
	}
	select {
	case err := <-secondClosed:
		if err != nil {
			t.Errorf("concurrent Close: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("concurrent Close did not drain")
	}
}
