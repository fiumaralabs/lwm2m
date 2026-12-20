package bootstrap

import (
	"context"
	"errors"
	"testing"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/link"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

func TestFinishCorrectiveRetry(t *testing.T) {
	const ep = "retry-finish"
	h := newHarness(t, func(cfg *Config) {
		cfg.CorrectFinish = func(ctx context.Context, endpoint string, result codes.Code, links []link.Entry) *BootstrapConfig {
			if endpoint != ep || result != codes.NotAcceptable || len(links) == 0 {
				t.Errorf("callback: endpoint %q result %v links %v", endpoint, result, links)
			}
			corrected := c1("coaps://server.example:5684", "identity", "abcdefghijklmnop")
			corrected.ToDelete = []string{"/1/0"}
			return corrected
		}
	})
	path := p("/1/0/5")
	h.put(ep, &BootstrapConfig{Writes: []Write{{Path: path, Nodes: []lwm2m.Node{lwm2m.ValueNode(path, lwm2m.Integer(86400))}}}})
	c := h.client(ep, testclient.Config{Version: "1.1"})
	first := true
	c.SetOverride(func(r testclient.Request) (codes.Code, *lwm2m.ContentFormat, []byte, bool) {
		if r.Code == codes.POST && r.Path == "/bs" && first {
			first = false
			return codes.NotAcceptable, nil, nil, true
		}
		return 0, nil, nil, false
	})
	r, err := c.BootstrapRequest(h.ctx, c.BootstrapQuery(nil))
	mustCode(t, r, err, codes.Changed)
	result := h.result()
	var finishes []codes.Code
	for _, step := range result.Steps {
		if step.Code == codes.POST {
			finishes = append(finishes, step.Result)
		}
	}
	if len(finishes) != 2 || finishes[0] != codes.NotAcceptable || finishes[1] != codes.Changed || result.Err != nil {
		t.Fatalf("Finish attempts = %v, error %v; want [4.06 2.04], nil", finishes, result.Err)
	}
	if got, want := methods(c.Requests()), "PUT /1/0/5, POST /bs, GET /, DELETE /1/0, PUT /0/0, PUT /1/0, POST /bs"; got != want {
		t.Fatalf("requests %q, want %q", got, want)
	}
}

func TestFinishCorrectiveRetryStops(t *testing.T) {
	for _, tc := range []struct {
		name                             string
		retries, wantFinishes, wantCalls int
		giveUp                           bool
	}{
		{"give up", 0, 1, 1, true},
		{"default bound", 0, 2, 1, false},
		{"configured bound", 2, 3, 2, false},
		{"disabled", -1, 1, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			h := newHarness(t, func(cfg *Config) {
				cfg.FinishRetries = tc.retries
				cfg.CorrectFinish = func(context.Context, string, codes.Code, []link.Entry) *BootstrapConfig {
					calls++
					if tc.giveUp {
						return nil
					}
					return &BootstrapConfig{}
				}
			})
			h.put("stop", &BootstrapConfig{})
			c := h.client("stop", testclient.Config{Version: "1.1"})
			c.SetOverride(func(r testclient.Request) (codes.Code, *lwm2m.ContentFormat, []byte, bool) {
				if r.Code == codes.POST && r.Path == "/bs" {
					return codes.NotAcceptable, nil, nil, true
				}
				return 0, nil, nil, false
			})
			r, err := c.BootstrapRequest(h.ctx, c.BootstrapQuery(nil))
			mustCode(t, r, err, codes.Changed)
			result := h.result()
			finishes := 0
			for _, step := range result.Steps {
				if step.Code == codes.POST && step.Result == codes.NotAcceptable {
					finishes++
				}
			}
			if !errors.Is(result.Err, ErrFinishRejected) || finishes != tc.wantFinishes || calls != tc.wantCalls {
				t.Fatalf("result error %v, finish attempts %d, callback calls %d; want rejection, %d, %d", result.Err, finishes, calls, tc.wantFinishes, tc.wantCalls)
			}
		})
	}
}
