package operations_test

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/operations"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

func TestExecutorWriteAttributesRemoval(t *testing.T) {
	h := setup(t, operations.ExecutorOptions{})
	c := h.register(t)
	p := lwm2m.MustParsePath("/3/0/0")
	h.wait(t, h.submit(t, "write-attributes", `{"path":"/3/0/0","attributes":{"pmin":10,"pmax":20}}`), operations.Succeeded)
	if !strings.Contains(strings.Join(c.Attributes(p), ","), "pmin=10") {
		t.Fatalf("attribute not set: %v", c.Attributes(p))
	}
	h.wait(t, h.submit(t, "write-attributes", `{"path":"/3/0/0","attributes":{"pmin":null}}`), operations.Succeeded)
	got := strings.Join(c.Attributes(p), ",")
	if strings.Contains(got, "pmin") || !strings.Contains(got, "pmax=20") {
		t.Fatalf("incorrect attributes after removal: %s", got)
	}
}

func TestExecutorSyncClockGateway(t *testing.T) {
	now := time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC)
	h := setup(t, operations.ExecutorOptions{Now: func() time.Time { return now }})
	c := h.register(t)
	c.Set(lwm2m.MustParsePath("/25/0/0"), lwm2m.String("device"))
	c.Set(lwm2m.MustParsePath("/25/0/1"), lwm2m.String("d01"))
	if _, err := c.Register(h.ctx); err != nil {
		t.Fatal(err)
	}
	c.SetOverride(func(r testclient.Request) (codes.Code, *lwm2m.ContentFormat, []byte, bool) {
		if r.Path == "/d01/3/0/13" {
			return codes.Changed, nil, nil, true
		}
		return 0, nil, nil, false
	})
	o := operations.New("t", "dev", "sync-clock", json.RawMessage(`{}`), nil, now)
	o.Prefix = "d01"
	if _, err := h.e.Submit(h.ctx, "t", o); err != nil {
		t.Fatal(err)
	}
	h.wait(t, o, operations.Succeeded)
	r, ok := c.LastRequest()
	if !ok || r.Path != "/d01/3/0/13" || r.Code != codes.PUT || r.Format == nil || *r.Format != lwm2m.FormatText || string(r.Body) != strconv.FormatInt(now.Unix(), 10) {
		t.Fatalf("clock write: %+v", r)
	}
}

func TestExecutorSyncClock(t *testing.T) {
	now := time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC)
	h := setup(t, operations.ExecutorOptions{Now: func() time.Time { return now }})
	c := h.register(t)
	p := lwm2m.MustParsePath("/3/0/13")
	c.Set(p, lwm2m.Time(0))
	h.wait(t, h.submit(t, "sync-clock", `{}`), operations.Succeeded)
	o := h.wait(t, h.submit(t, "read", `{"paths":["/3/0/13"]}`), operations.Succeeded)
	if !strings.Contains(string(o.Result), now.Format(time.RFC3339)) {
		t.Fatalf("wrong clock result: %s", o.Result)
	}
}
