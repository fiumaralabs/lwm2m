package server_test

import (
	"testing"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

// The client scripts download and installation; no download host or device is used.
func TestETSFirmwarePullInstall(t *testing.T) {
	for _, tc := range []struct {
		id                 string
		result, finalState int64
	}{
		{"771", 1, 0},
		{"779", 8, 2},
	} {
		t.Run(tc.id, func(t *testing.T) {
			h := newHarness(t)
			ep := "ets-" + tc.id
			c := h.device(testclient.Config{Endpoint: ep, Version: "1.1"})
			c.Set(p("/5/0/1"), lwm2m.String(""))
			c.Set(p("/5/0/3"), lwm2m.Integer(0))
			c.Set(p("/5/0/5"), lwm2m.Integer(0))
			c.Set(p("/3/0/3"), lwm2m.String("1.2.3"))
			reg, err := c.Register(h.ctx)
			mustCode(t, reg, err, "2.01")
			read := func(path string, value lwm2m.Value) {
				t.Helper()
				r, err := h.srv.Read(h.ctx, ep, p(path), server.ReadOptions{})
				mustResp(t, r, err, "2.05")
				req, ok := c.LastRequest()
				if !ok || req.Code != codes.GET || req.Path != path {
					t.Fatalf("wire read = %+v", req)
				}
				etsFirmwareHas(t, r, path, value)
			}
			read("/5/0/3", lwm2m.Integer(0))
			read("/3/0/3", lwm2m.String("1.2.3"))
			write := func(uri string) {
				t.Helper()
				path := p("/5/0/1")
				r, err := h.srv.Write(h.ctx, ep, path, []lwm2m.Node{lwm2m.ValueNode(path, lwm2m.String(uri))}, server.WriteOptions{})
				mustResp(t, r, err, "2.04")
				req, ok := c.LastRequest()
				if !ok || req.Code != codes.PUT || req.Path != "/5/0/1" || string(req.Body) != uri {
					t.Fatalf("wire URI write = %+v", req)
				}
			}
			write("")
			write("https://example.invalid/firmware")
			c.Set(p("/5/0/3"), lwm2m.Integer(1))
			read("/5/0/3", lwm2m.Integer(1))
			read("/5/0/5", lwm2m.Integer(0))
			c.Set(p("/5/0/3"), lwm2m.Integer(2))
			read("/5/0/3", lwm2m.Integer(2))
			r, err := h.srv.Execute(h.ctx, ep, p("/5/0/2"), "")
			mustResp(t, r, err, "2.04")
			req, ok := c.LastRequest()
			if !ok || req.Code != codes.POST || req.Path != "/5/0/2" || len(req.Body) != 0 {
				t.Fatalf("wire execute = %+v", req)
			}
			c.Set(p("/5/0/3"), lwm2m.Integer(3))
			read("/5/0/3", lwm2m.Integer(3))
			read("/5/0/5", lwm2m.Integer(0))
			c.Set(p("/5/0/3"), lwm2m.Integer(tc.finalState))
			c.Set(p("/5/0/5"), lwm2m.Integer(tc.result))
			version := "1.2.3"
			if tc.result == 1 {
				version = "1.2.4"
				c.Set(p("/3/0/3"), lwm2m.String(version))
			}
			read("/5/0/5", lwm2m.Integer(tc.result))
			read("/5/0/3", lwm2m.Integer(tc.finalState))
			read("/3/0/3", lwm2m.String(version))
		})
	}
}
