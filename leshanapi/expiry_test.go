package leshanapi

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

func TestLifetimeExpiryEventStream(t *testing.T) {
	e := newEnv(t, func(c *server.Config, _ *Options) { c.ExpiryCheck = 25 * time.Millisecond })
	ctx, cancel := context.WithTimeout(e.ctx, 6*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, e.http.URL+"/api/event", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("event stream: %s %q", resp.Status, resp.Header.Get("Content-Type"))
	}

	e.device(testclient.Config{Endpoint: "silent", Lifetime: 2})
	live := e.device(testclient.Config{Endpoint: "live", Lifetime: 2})
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	done := make(chan struct{})
	finished := make(chan struct{})
	defer func() { close(done); <-finished }()
	updateErr := make(chan string, 1)
	go func() {
		defer close(finished)
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
				r, err := live.Update(ctx, nil, nil)
				if err != nil {
					updateErr <- err.Error()
					return
				}
				if r.Code != codes.Changed {
					updateErr <- r.Code.String()
					return
				}
			}
		}
	}()

	scanner := bufio.NewScanner(resp.Body)
	var event, data string
	expired := false
	for scanner.Scan() {
		line := scanner.Text()
		switch {
		case strings.HasPrefix(line, "event: "):
			event = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			data = strings.TrimPrefix(line, "data: ")
		case line == "" && event != "":
			var payload struct {
				Endpoint     string `json:"endpoint"`
				Registration struct {
					Endpoint string `json:"endpoint"`
				} `json:"registration"`
			}
			if err := json.Unmarshal([]byte(data), &payload); err != nil {
				t.Fatalf("invalid %s payload: %v", event, err)
			}
			if event == "DEREGISTRATION" {
				if payload.Endpoint != "silent" || expired {
					t.Fatalf("unexpected deregistration: %s", data)
				}
				expired = true
			}
			if expired && event == "UPDATED" && payload.Registration.Endpoint == "live" {
				if status, _ := e.raw("GET", "/clients/silent", ""); status != http.StatusNotFound {
					t.Fatalf("silent client status = %d, want 404", status)
				}
				if status, _ := e.raw("GET", "/clients/live", ""); status != http.StatusOK {
					t.Fatalf("live client status = %d, want 200", status)
				}
				select {
				case msg := <-updateErr:
					t.Fatalf("live update: %s", msg)
				default:
				}
				return
			}
			event, data = "", ""
		}
	}
	t.Fatalf("stream ended before expiry and live update (expired=%t): %v", expired, scanner.Err())
}
