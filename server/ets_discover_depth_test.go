package server_test

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/attr"
	"github.com/fiumaralabs/lwm2m/link"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

// The test client does not implement Discover depth. This scripted C.4
// responder supplies link-format fixtures over UDP, not client conformance.
// Write-Attributes still runs through the test client's normal handler.
func etsDepthClient(t *testing.T, h *harness, ep string) *testclient.Client {
	t.Helper()
	c := h.device(testclient.Config{Endpoint: ep, Version: "1.2"})
	c.Set(p("/1/0/2"), lwm2m.Integer(1))
	c.Set(p("/1/0/3"), lwm2m.Integer(10))
	c.SetOverride(func(r testclient.Request) (codes.Code, *lwm2m.ContentFormat, []byte, bool) {
		if r.Code != codes.GET || r.Path != "/3" || r.Accept == nil || *r.Accept != lwm2m.FormatLinkFormat {
			return 0, nil, nil, false
		}
		var depth int
		if len(r.Queries) != 1 {
			return codes.BadRequest, nil, nil, true
		}
		if _, err := fmt.Sscanf(r.Queries[0], "depth=%d", &depth); err != nil {
			return codes.BadRequest, nil, nil, true
		}
		attrs := func(path string) string {
			a := c.Attributes(p(path))
			if len(a) == 0 {
				return ""
			}
			return ";" + strings.Join(a, ";")
		}
		objectAttrs := attrs("/3")
		if objectAttrs == "" {
			objectAttrs = ";pmin=1;pmax=10"
		}
		parts := []string{"</3>" + objectAttrs, "</3/0>" + attrs("/3/0")}
		if depth >= 2 {
			for _, id := range []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 11, 16} {
				path := fmt.Sprintf("/3/0/%d", id)
				extra := ""
				if id >= 6 && id <= 8 {
					extra = ";dim=2"
				}
				parts = append(parts, "<"+path+">"+extra+attrs(path))
				if depth >= 3 && id >= 6 && id <= 8 {
					for n := 0; n < 2; n++ {
						ri := fmt.Sprintf("%s/%d", path, n)
						parts = append(parts, "<"+ri+">"+attrs(ri))
					}
				}
			}
		}
		f := lwm2m.FormatLinkFormat
		return codes.Content, &f, []byte(strings.Join(parts, ",")), true
	})
	r, err := c.Register(h.ctx)
	mustCode(t, r, err, "2.01")
	return c
}

func etsCheckWire(t *testing.T, c *testclient.Client, code codes.Code, path string, queries []string, discover bool) {
	t.Helper()
	r, ok := c.LastRequest()
	if !ok || r.Code != code || r.Path != path || !slices.Equal(r.Queries, queries) || r.Format != nil || len(r.Body) != 0 {
		t.Fatalf("wire request = %+v, want %s %s %v", r, code, path, queries)
	}
	if discover {
		if r.Accept == nil || *r.Accept != lwm2m.FormatLinkFormat {
			t.Fatalf("Discover Accept = %v", r.Accept)
		}
	} else if r.Accept != nil {
		t.Fatalf("Write-Attributes Accept = %v", r.Accept)
	}
}

func etsCheckLinks(t *testing.T, r *server.Response, want map[string]map[string]string) {
	t.Helper()
	if !r.HasFormat || r.ContentFormat != lwm2m.FormatLinkFormat {
		t.Fatalf("response content format: %+v", r)
	}
	ls, err := link.Parse(string(r.Payload))
	if err != nil {
		t.Fatal(err)
	}
	entries, err := link.ParseDiscover(ls, "")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]map[string]string{}
	for _, e := range entries {
		path := e.Path.String()
		if _, ok := got[path]; ok {
			t.Fatalf("duplicate link %s", path)
		}
		got[path] = map[string]string{}
		for _, a := range e.Attrs {
			if _, ok := got[path][a.Name]; ok {
				t.Fatalf("duplicate attribute %s on %s", a.Name, path)
			}
			got[path][a.Name] = attr.FormatValue(a.Value)
		}
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("links = %#v\nwant  = %#v", got, want)
	}
}

func etsDiscover(t *testing.T, h *harness, c *testclient.Client, ep string, depth int, want map[string]map[string]string) {
	t.Helper()
	r, err := h.srv.Discover(h.ctx, ep, p("/3"), &depth)
	resp := mustResp(t, r, err, "2.05")
	etsCheckWire(t, c, codes.GET, "/3", []string{fmt.Sprintf("depth=%d", depth)}, true)
	etsCheckLinks(t, resp, want)
}
func etsWriteAttrs(t *testing.T, h *harness, c *testclient.Client, ep, path string, attrs ...string) {
	t.Helper()
	r, err := h.srv.WriteAttributes(h.ctx, ep, p(path), attrs)
	mustResp(t, r, err, "2.04")
	etsCheckWire(t, c, codes.PUT, path, attrs, false)
}
func etsDepthLinks(depth int) map[string]map[string]string {
	out := map[string]map[string]string{"/3": {"pmin": "1", "pmax": "10"}, "/3/0": {}}
	if depth >= 2 {
		for _, id := range []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 11, 16} {
			path := fmt.Sprintf("/3/0/%d", id)
			out[path] = map[string]string{}
			if id >= 6 && id <= 8 {
				out[path]["dim"] = "2"
				if depth >= 3 {
					for n := 0; n < 2; n++ {
						out[fmt.Sprintf("%s/%d", path, n)] = map[string]string{}
					}
				}
			}
		}
	}
	return out
}

func TestETSDiscoverDepth1(t *testing.T) {
	h := newHarness(t)
	c := etsDepthClient(t, h, "ets-264")
	etsDiscover(t, h, c, "ets-264", 1, etsDepthLinks(1))
	etsWriteAttrs(t, h, c, "ets-264", "/3/0", "pmax=200")
	want := etsDepthLinks(1)
	want["/3/0"]["pmax"] = "200"
	etsDiscover(t, h, c, "ets-264", 1, want)
	if n := len(c.Requests()); n != 3 {
		t.Fatalf("requests = %d, want 3", n)
	}
}

func TestETSDiscoverDepth3(t *testing.T) {
	h := newHarness(t)
	c := etsDepthClient(t, h, "ets-266")
	etsDiscover(t, h, c, "ets-266", 2, etsDepthLinks(2))
	etsWriteAttrs(t, h, c, "ets-266", "/3", "pmin=10", "pmax=200")
	etsWriteAttrs(t, h, c, "ets-266", "/3/0/7", "lt=1", "gt=6", "st=1")
	etsWriteAttrs(t, h, c, "ets-266", "/3/0/7/1", "gt=8")
	// ETS 6.3.34 omits /3 and moves object attributes to /3/0. This
	// contradicts int-264; retain attributes on /3 instead of the erratum.
	want := etsDepthLinks(3)
	want["/3"] = map[string]string{"pmin": "10", "pmax": "200"}
	want["/3/0/7"] = map[string]string{"dim": "2", "lt": "1", "gt": "6", "st": "1"}
	want["/3/0/7/1"]["gt"] = "8"
	etsDiscover(t, h, c, "ets-266", 3, want)
	if n := len(c.Requests()); n != 5 {
		t.Fatalf("requests = %d, want 5", n)
	}
}

func TestETSDiscoverDepthInvalid(t *testing.T) {
	h := newHarness(t)
	c := etsDepthClient(t, h, "ets-invalid")
	before := len(c.Requests())
	for _, depth := range []int{-1, 4} {
		if _, err := h.srv.Discover(h.ctx, "ets-invalid", p("/3"), &depth); !errors.Is(err, server.ErrBadRequest) {
			t.Errorf("depth %d: %v", depth, err)
		}
	}
	if n := len(c.Requests()); n != before {
		t.Fatalf("invalid depth sent %d requests", n-before)
	}
}
