package leshanapi

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/testclient"
)

func TestDelayedQueueTimeoutAndDropReleaseCapacity(t *testing.T) {
	for _, mode := range []string{"timeout", "deregister", "replace"} {
		t.Run(mode, func(t *testing.T) {
			e := newEnv(t, func(c *server.Config, o *Options) {
				c.QueueAwake = 100 * time.Millisecond
				c.AsyncLimit = 1
				o.DelayedQueueMode = true
				o.Timeout = 500 * time.Millisecond
			})
			c := e.device(testclient.Config{Endpoint: "q", Queue: true})
			waitFor(t, "client asleep", func() bool { return !e.srv.Awake("q") })
			events := sseEvents(t, e, "/event?ep=q")
			code, _ := e.raw(http.MethodGet, "/clients/q/3/0/0", "")
			if code != http.StatusOK {
				t.Fatalf("queue: %d", code)
			}
			code, _ = e.raw(http.MethodGet, "/clients/q/3/0/0", "")
			if code != http.StatusServiceUnavailable {
				t.Fatalf("full: %d", code)
			}
			switch mode {
			case "deregister":
				if _, err := c.Deregister(e.ctx); err != nil {
					t.Fatal(err)
				}
			case "replace":
				if _, err := c.Register(e.ctx); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "deregister" {
				c = e.device(testclient.Config{Endpoint: "q", Queue: true})
			}
			waitFor(t, "async capacity released", func() bool {
				result, err := e.srv.Async(e.ctx, "q", func(context.Context) (*server.Response, error) { return nil, nil })
				if err != nil {
					return false
				}
				<-result
				return true
			})
			if _, err := c.Update(e.ctx, nil, nil); err != nil {
				t.Fatal(err)
			}
			timer := time.NewTimer(300 * time.Millisecond)
			defer timer.Stop()
			for {
				select {
				case ev := <-events:
					if ev[0] == "REQUEST_RESPONSE" {
						t.Fatalf("unexpected result after %s: %v", mode, ev)
					}
				case <-timer.C:
					return
				}
			}
		})
	}
}
