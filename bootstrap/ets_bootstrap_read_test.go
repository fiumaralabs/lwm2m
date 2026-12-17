package bootstrap

import (
	"testing"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

// TestETSBootstrapRead simulates ETS 1.1-int-8 over UDP NoSec.
func TestETSBootstrapRead(t *testing.T) {
	const ep = "ets-int-8"
	h := newHarness(t)
	cfg := c1("coaps://server.example.com:5684", "int8-id", "int8-key")
	cfg.ACLs = map[uint16]ACLConfig{0: {ObjectID: 3, ObjectInstanceID: 0, ACLs: map[uint16]uint16{0: 31}, Owner: 65535}}
	cfg.Read = []string{"/1", "/2"}
	h.put(ep, cfg)
	c := h.client(ep, testclient.Config{Version: "1.1"})

	fin, result := h.bootstrap(c, c.BootstrapQuery(nil))
	if fin != codes.Changed || result.Err != nil || result.Endpoint != ep {
		t.Fatalf("finish %v, result %+v", fin, result)
	}
	if got, want := methods(c.Requests()), "PUT /0/0, PUT /1/0, PUT /2/0, GET /1, GET /2, POST /bs"; got != want {
		t.Fatalf("requests %q, want %q", got, want)
	}
	wantResults := []codes.Code{codes.Changed, codes.Changed, codes.Changed, codes.Content, codes.Content, codes.Changed}
	if len(result.Steps) != len(wantResults) {
		t.Fatalf("steps %+v, want %d", result.Steps, len(wantResults))
	}
	for i, want := range wantResults {
		if result.Steps[i].Result != want {
			t.Errorf("step %d = %+v, want response %v", i, result.Steps[i], want)
		}
	}
	for path, want := range map[string]lwm2m.Value{
		"/0/0/0":  lwm2m.String("coaps://server.example.com:5684"),
		"/0/0/2":  lwm2m.Integer(int64(ModePSK)),
		"/0/0/3":  lwm2m.Opaque([]byte("int8-id")),
		"/0/0/5":  lwm2m.Opaque([]byte("int8-key")),
		"/0/0/10": lwm2m.Integer(1),
	} {
		if value, ok := c.Get(p(path)); !ok || !value.Equal(want) {
			t.Errorf("provisioned %s = %v, present %v; want %v", path, value, ok, want)
		}
	}
	for object, values := range map[string]map[string]lwm2m.Value{
		"/1": {"/1/0/0": lwm2m.Integer(1), "/1/0/1": lwm2m.Integer(86400), "/1/0/7": lwm2m.String("U")},
		"/2": {"/2/0/0": lwm2m.Integer(3), "/2/0/1": lwm2m.Integer(0), "/2/0/2/0": lwm2m.Integer(31), "/2/0/3": lwm2m.Integer(65535)},
	} {
		got := make(map[string]lwm2m.Value)
		for _, n := range result.Reads[object] {
			if n.Kind == lwm2m.KindValue {
				got[n.Path.String()] = n.Value
			}
		}
		for path, want := range values {
			if value, ok := got[path]; !ok || !value.Equal(want) {
				t.Errorf("decoded %s: %s = %v, present %v; want %v", object, path, value, ok, want)
			}
		}
	}
}
