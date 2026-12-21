package leshanapi

import (
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/testclient"
	"net/http"
	"testing"
	"time"
)

func TestDelayedQueueCompositeAndObserve(t *testing.T) {
	for _, tc := range []struct{ path, wantPath string }{
		{"/clients/q/composite?pathformat=SENML_CBOR&nodeformat=SENML_CBOR&paths=/3/0/0", ""},
		{"/clients/q/3/0/0/observe", "/3/0/0"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			e := newEnv(t, func(c *server.Config, o *Options) { c.QueueAwake = 100 * time.Millisecond; o.DelayedQueueMode = true })
			c := e.device(testclient.Config{Endpoint: "q", Queue: true})
			waitFor(t, "client asleep", func() bool { return !e.srv.Awake("q") })
			events := sseEvents(t, e, "/event?ep=q")
			method := http.MethodGet
			if tc.wantPath != "" {
				method = http.MethodPost
			}
			code, body := e.raw(method, tc.path, "")
			d := body.(map[string]any)
			if code != http.StatusOK || d["delayed"] != true {
				t.Fatalf("delayed: %d %#v", code, body)
			}
			if tc.wantPath == "" {
				if _, ok := d["path"]; ok {
					t.Fatalf("composite path must be omitted: %#v", d)
				}
			} else if d["path"] != tc.wantPath {
				t.Fatalf("path: %#v", d)
			}
			if _, err := c.Update(e.ctx, nil, nil); err != nil {
				t.Fatal(err)
			}
			event := nextSSE(t, events, "REQUEST_RESPONSE").(map[string]any)
			if event["requestId"] != d["requestId"] {
				t.Fatalf("request id: %#v", event)
			}
			if response, ok := event["response"].(map[string]any); !ok || response["status"] != "CONTENT(205)" {
				t.Fatalf("result: %#v", event)
			}
		})
	}
}
