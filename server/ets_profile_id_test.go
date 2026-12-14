package server_test

import (
	"testing"

	"github.com/fiumaralabs/lwm2m/link"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/testclient"
)

// ETS 1.2-int-110 and 1.2-int-111 use the preconfigured C.1 profile.
func TestETSProfileIDRegistration(t *testing.T) {
	for _, tc := range []struct {
		name    string
		payload []byte
		want    []uint16
	}{
		{name: "int-110", want: []uint16{1, 3}},
		{name: "int-111", payload: []byte("</4/0>"), want: []uint16{1, 3, 4}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, func(c *server.Config) {
				c.Profiles = map[string][]link.Object{
					"6:27354b9a": {{ID: 1, Instances: []uint16{0}}, {ID: 3, Instances: []uint16{0}}},
				}
			})
			c := h.device(testclient.Config{Endpoint: tc.name, Version: "1.2"})
			r, err := c.RegisterRaw(h.ctx, []string{"ep=" + tc.name, "lt=86400", "lwm2m=1.2", "pid=6:27354b9a"}, tc.payload, tc.payload != nil)
			mustCode(t, r, err, "2.01")
			reg, ok := h.srv.Store().ByEndpoint(tc.name)
			if !ok {
				t.Fatal("registration not stored")
			}
			if len(reg.Objects) != len(tc.want) {
				t.Fatalf("objects = %+v, want instances %v/0", reg.Objects, tc.want)
			}
			for _, id := range tc.want {
				if !reg.HasInstance(id, 0) {
					t.Errorf("missing /%d/0 in %+v", id, reg.Objects)
				}
			}
		})
	}
}

// Unknown profile IDs without an object list are rejected with 4.09.
func TestETSProfileIDUnknown(t *testing.T) {
	h := newHarness(t)
	c := h.device(testclient.Config{Endpoint: "unknown-profile", Version: "1.2"})
	r, err := c.RegisterRaw(h.ctx, []string{"ep=unknown-profile", "lt=86400", "lwm2m=1.2", "pid=6:27354b9a"}, nil, false)
	mustCode(t, r, err, "4.09")
	if _, ok := h.srv.Store().ByEndpoint("unknown-profile"); ok {
		t.Fatal("unknown profile registration was stored")
	}
}
