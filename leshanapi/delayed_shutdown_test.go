package leshanapi

import (
	"net/http"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/testclient"
)

func TestDelayedQueueShutdownReapsWorkers(t *testing.T) {
	e := newEnv(t, func(c *server.Config, o *Options) {
		c.QueueAwake = 100 * time.Millisecond
		c.AsyncLimit = 12
		o.DelayedQueueMode = true
		o.Timeout = time.Hour
	})
	e.device(testclient.Config{Endpoint: "q", Queue: true})
	waitFor(t, "client asleep", func() bool { return !e.srv.Awake("q") })
	for i := 0; i < 12; i++ {
		code, _ := e.raw(http.MethodGet, "/clients/q/3/0/0", "")
		if code != http.StatusOK {
			t.Fatalf("request %d: %d", i, code)
		}
	}
	done := make(chan error, 1)
	go func() { done <- e.srv.Close() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("server close did not reap delayed workers")
	}
}
