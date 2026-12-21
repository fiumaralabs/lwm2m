package leshanapi

import (
	"context"
	"encoding/json"
	"net/http"

	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/testclient"
)

func TestDelayedQueueRead(t *testing.T) {
	e := newEnv(t, func(c *server.Config, o *Options) {
		c.QueueAwake = 100 * time.Millisecond
		o.DelayedQueueMode = true
	})
	c := e.device(testclient.Config{Endpoint: "q", Queue: true})
	waitFor(t, "client asleep", func() bool { return !e.srv.Awake("q") })
	events := sseEvents(t, e, "/event?ep=q")
	other := sseEvents(t, e, "/event?ep=other")
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, e.http.URL+"/api/clients/q/3/0/0", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("delayed request blocked: %v", err)
	}
	defer resp.Body.Close()
	var delayed map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&delayed); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 200 || delayed["ep"] != "q" || delayed["path"] != "/3/0/0" || delayed["delayed"] != true || delayed["response"] != nil || delayed["requestId"] == "" {
		t.Fatalf("delayed: %d %#v", resp.StatusCode, delayed)
	}
	if _, exists := delayed["response"]; exists {
		t.Fatalf("Leshan omits null response: %#v", delayed)
	}
	if _, err := c.Update(e.ctx, nil, nil); err != nil {
		t.Fatal(err)
	}
	got := nextSSE(t, events, "REQUEST_RESPONSE").(map[string]any)
	if got["ep"] != "q" || got["path"] != delayed["path"] || got["requestId"] != delayed["requestId"] || got["delayed"] != true {
		t.Fatalf("event: %#v", got)
	}
	value, ok := got["response"].(map[string]any)
	if !ok || value["status"] != "CONTENT(205)" {
		t.Fatalf("response: %#v", got)
	}
	golden(t, "delayed response", value, `{"status":"CONTENT(205)","valid":true,"success":true,"failure":false,"content":{"id":0,"kind":"singleResource","type":"STRING","value":"Zephyr"}}`)
	timer := time.NewTimer(300 * time.Millisecond)
	defer timer.Stop()
	for {
		select {
		case ev := <-other:
			if ev[0] == "REQUEST_RESPONSE" {
				t.Fatalf("wrong endpoint: %v", ev)
			}
		case ev := <-events:
			if ev[0] == "REQUEST_RESPONSE" {
				t.Fatalf("duplicate: %v", ev)
			}
		case <-timer.C:
			return
		}
	}
}
