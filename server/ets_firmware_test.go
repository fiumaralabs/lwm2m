package server_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

// These exchanges use our UDP test client, not physical or third-party devices.
func etsFirmwareClient(t *testing.T, h *harness, endpoint string) *testclient.Client {
	t.Helper()
	c := h.device(testclient.Config{Endpoint: endpoint, Version: "1.1"})
	f := testclient.NewFirmware(c, testclient.FirmwareConfig{Version: "1.1", Protocols: []int64{2}, Delivery: 0})
	r, err := f.Register(h.ctx)
	mustCode(t, r, err, "2.01")
	return c
}

func etsFirmwareRead(t *testing.T, h *harness, endpoint string) *server.Response {
	t.Helper()
	format := lwm2m.FormatTLV
	r, err := h.srv.Read(h.ctx, endpoint, p("/5/0"), server.ReadOptions{Accept: &format})
	mustResp(t, r, err, "2.05")
	if !r.HasFormat || r.ContentFormat != format || r.DecodeErr != nil {
		t.Fatalf("firmware read format/decode: %+v", r)
	}
	return r
}

func etsFirmwareHas(t *testing.T, r *server.Response, path string, v lwm2m.Value) {
	t.Helper()
	if !slices.ContainsFunc(r.Nodes, func(n lwm2m.Node) bool { return n.Path == p(path) && n.Value.Equal(v) }) {
		t.Fatalf("missing %s = %v in %s", path, v, lwm2m.FormatNodes(r.Nodes))
	}
}

func TestETSFirmwareRead(t *testing.T) {
	h := newHarness(t)
	c := etsFirmwareClient(t, h, "ets-751")
	r := etsFirmwareRead(t, h, "ets-751")
	req, ok := c.LastRequest()
	if !ok || req.Code != codes.GET || req.Path != "/5/0" || req.Accept == nil || *req.Accept != lwm2m.FormatTLV {
		t.Fatalf("wire read = %+v", req)
	}
	etsFirmwareHas(t, r, "/5/0/3", lwm2m.Integer(0))
	etsFirmwareHas(t, r, "/5/0/5", lwm2m.Integer(0))
	etsFirmwareHas(t, r, "/5/0/8/0", lwm2m.Integer(2))
	etsFirmwareHas(t, r, "/5/0/9", lwm2m.Integer(0))
}

func TestETSFirmwarePackageURI(t *testing.T) {
	h := newHarness(t)
	c := etsFirmwareClient(t, h, "ets-756")
	packageServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/firmware" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte("test firmware"))
	}))
	defer packageServer.Close()
	// ETS prints Package Resource ID:0, but its URI description requires ID:1.
	write := func(uri string) {
		t.Helper()
		r, err := h.srv.Write(h.ctx, "ets-756", p("/5/0/1"), []lwm2m.Node{lwm2m.ValueNode(p("/5/0/1"), lwm2m.String(uri))}, server.WriteOptions{})
		mustResp(t, r, err, "2.04")
		req, ok := c.LastRequest()
		if !ok || req.Code != codes.PUT || req.Path != "/5/0/1" || string(req.Body) != uri {
			t.Fatalf("wire URI write = %+v", req)
		}
	}
	write("")
	r := etsFirmwareRead(t, h, "ets-756")
	etsFirmwareHas(t, r, "/5/0/3", lwm2m.Integer(0))
	etsFirmwareHas(t, r, "/5/0/5", lwm2m.Integer(0))
	write(packageServer.URL + "/firmware")
	deadline := time.Now().Add(3 * time.Second)
	for {
		r = etsFirmwareRead(t, h, "ets-756")
		if slices.ContainsFunc(r.Nodes, func(n lwm2m.Node) bool { return n.Path == p("/5/0/3") && n.Value.Equal(lwm2m.Integer(2)) }) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("download did not finish: %s", lwm2m.FormatNodes(r.Nodes))
		}
		time.Sleep(10 * time.Millisecond)
	}
	etsFirmwareHas(t, r, "/5/0/5", lwm2m.Integer(0))
}
