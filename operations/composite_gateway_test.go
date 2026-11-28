package operations_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/operations"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

func TestExecutorCompositeGateway(t *testing.T) {
	for _, tc := range []struct{ kind, body string }{
		{"read", `{"paths":["/3/0/0","/1/0/1"]}`},
		{"write", `{"values":[{"path":"/1/0/1","type":"integer","value":42}]}`},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			h := setup(t, operations.ExecutorOptions{})
			c := h.register(t)
			c.Set(lwm2m.MustParsePath("/25/0/0"), lwm2m.String("device"))
			c.Set(lwm2m.MustParsePath("/25/0/1"), lwm2m.String("d01"))
			if _, err := c.Register(h.ctx); err != nil {
				t.Fatal(err)
			}
			c.SetOverride(func(r testclient.Request) (codes.Code, *lwm2m.ContentFormat, []byte, bool) {
				if r.Path == "/25" {
					return 0, nil, nil, false
				}
				return codes.Changed, nil, nil, true
			})
			o := operations.New("t", "dev", tc.kind, json.RawMessage(tc.body), nil, time.Now())
			o.Prefix = "d01"
			if _, err := h.e.Submit(h.ctx, "t", o); err != nil {
				t.Fatalf("submit: %v", err)
			}
			h.wait(t, o, operations.Succeeded)
		})
	}
}
