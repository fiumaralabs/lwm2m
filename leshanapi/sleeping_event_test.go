package leshanapi

import (
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/testclient"
)

func TestSleepingEventStream(t *testing.T) {
	const awake = 300 * time.Millisecond
	e := newEnv(t, func(c *server.Config, _ *Options) { c.QueueAwake = awake })
	ch := sseEvents(t, e, "/event")
	c := e.device(testclient.Config{Endpoint: "sleeper", Queue: true})
	nextSSE(t, ch, "AWAKE")
	time.Sleep(awake / 2)
	if _, err := c.Update(e.ctx, nil, nil); err != nil {
		t.Fatal(err)
	}
	until := time.NewTimer(awake * 3 / 4)
	for {
		select {
		case ev := <-ch:
			if ev[0] == "SLEEPING" {
				t.Fatalf("early sleeping: %v", ev)
			}
		case <-until.C:
			goto expired
		}
	}
expired:
	golden(t, "sleeping", nextSSE(t, ch, "SLEEPING"), `{"ep":"sleeper"}`)
	e.device(testclient.Config{Endpoint: "nonqueue"})
	d := e.device(testclient.Config{Endpoint: "gone", Queue: true})
	if _, err := d.Deregister(e.ctx); err != nil {
		t.Fatal(err)
	}
	end := time.NewTimer(awake * 2)
	for {
		select {
		case ev := <-ch:
			if ev[0] == "SLEEPING" {
				t.Fatalf("unexpected sleeping event: %v", ev)
			}
		case <-end.C:
			return
		}
	}
}
