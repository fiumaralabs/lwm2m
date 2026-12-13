package server_test

import (
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

func TestRawWriteRegistrationLifetime(t *testing.T) {
	for _, tc := range []struct {
		name, target, resource string
		value                  int64
		reject                 bool
		want                   time.Duration
	}{
		{"resource", "/1/0/1", "/1/0/1", 30, false, 30 * time.Second},
		{"instance", "/1/0", "/1/0/1", 40, false, 40 * time.Second},
		{"zero", "/1/0/1", "/1/0/1", 0, false, 0},
		{"rejected", "/1/0/1", "/1/0/1", 30, true, 600 * time.Second},
		{"other instance", "/1/1/1", "/1/1/1", 30, false, 600 * time.Second},
		{"negative", "/1/0/1", "/1/0/1", -1, false, 600 * time.Second},
		{"overflow", "/1/0/1", "/1/0/1", 1 << 32, false, 600 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, func(c *server.Config) { c.ShortServerID = 1 })
			c := h.device(testclient.Config{Endpoint: "raw-lifetime", Lifetime: 600})
			c.Set(p("/1/1/0"), lwm2m.Integer(2))
			c.Set(p("/1/1/1"), lwm2m.Integer(600))
			mustCode(mustRegister(h, c))
			if tc.reject {
				c.SetOverride(func(r testclient.Request) (codes.Code, *lwm2m.ContentFormat, []byte, bool) {
					if r.Code == codes.PUT || r.Code == codes.POST {
						return codes.Forbidden, nil, nil, true
					}
					return 0, nil, nil, false
				})
			}
			r, err := h.srv.Write(h.ctx, "raw-lifetime", p(tc.target), []lwm2m.Node{lwm2m.ValueNode(p(tc.resource), lwm2m.Integer(tc.value))}, server.WriteOptions{})
			wantCode := "2.04"
			if tc.reject {
				wantCode = "4.03"
			}
			mustResp(t, r, err, wantCode)
			reg, ok := h.srv.Store().ByEndpoint("raw-lifetime")
			if !ok || reg.Lifetime != tc.want {
				t.Fatalf("stored lifetime = %v, want %v", reg.Lifetime, tc.want)
			}
		})
	}
}
