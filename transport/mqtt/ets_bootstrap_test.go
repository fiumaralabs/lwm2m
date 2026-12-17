package mqtt

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/bootstrap"
	"github.com/fiumaralabs/lwm2m/link"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

// TestETSBootstrapOverMQTT exercises the int-19 exchange with a simulated
// client and an unsecured local broker. It does not test PSK, COSE, or the
// ETS pct 60 (generic CBOR); the harness uses SenML CBOR instead.
func TestETSBootstrapOverMQTT(t *testing.T) {
	e := newBSEnv(t, "", "", bootstrap.Config{})
	if got := e.b.Topic(ep); got != "lwm2m/bs/"+ep {
		t.Fatalf("bootstrap topic %q", got)
	}
	p := lwm2m.MustParsePath
	values := map[string]lwm2m.Value{
		"/0/1/0":  lwm2m.String("mqtt://server_1.example.com"),
		"/0/1/1":  lwm2m.Boolean(false),
		"/0/1/2":  lwm2m.Integer(0),
		"/0/1/3":  lwm2m.Opaque([]byte("identity")),
		"/0/1/5":  lwm2m.Opaque([]byte("secret")),
		"/0/1/10": lwm2m.Integer(1),
		"/0/1/26": lwm2m.Objlnk(24, 1),
		"/0/1/27": lwm2m.Objlnk(23, 1),
		"/1/1/0":  lwm2m.Integer(1),
		"/1/1/1":  lwm2m.Integer(86400),
		"/1/1/6":  lwm2m.Boolean(false),
		"/1/1/7":  lwm2m.String("M"),
		"/23/1/0": lwm2m.String("key-id"),
		"/23/1/1": lwm2m.Integer(0),
		"/23/1/2": lwm2m.String("0123456789abcdef"),
		"/24/1/6": lwm2m.String("client-id"),
	}
	writes := make([]bootstrap.Write, 0, 4)
	for _, object := range []string{"/0", "/1", "/23", "/24"} {
		w := bootstrap.Write{Path: p(object)}
		for path, v := range values {
			if p(path).Object() == w.Path.Object() {
				w.Nodes = append(w.Nodes, lwm2m.ValueNode(p(path), v))
			}
		}
		writes = append(writes, w)
	}
	if err := e.configs.Put(ep, &bootstrap.BootstrapConfig{Writes: writes, DiscoverAfterWrites: true}); err != nil {
		t.Fatal(err)
	}
	bc := newBootstrapClient("mqtt://bs.example.com")
	bc.Set(p("/3/0/16"), lwm2m.String("M"))
	bc.Set(p("/23/0/0"), lwm2m.String("bs-key"))
	bc.Set(p("/24/0/6"), lwm2m.String("bs-client"))
	d := newBSDevice(t, e.addr, e.b.Topic(ep), bc)
	pct := uint64(lwm2m.FormatSenMLCBOR)
	r, err := bc.BootstrapRequestWith(func() (*testclient.Response, error) {
		response := d.call(&Message{Operation: u64(OpBootstrapRequest), PCT: u64(pct)})
		return &testclient.Response{Code: Code(*response.Result)}, nil
	})
	if err != nil || r.Code != codes.Changed {
		t.Fatalf("bootstrap request: %+v, %v", r, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if code, err := bc.WaitFinish(ctx); err != nil || code != codes.Changed {
		t.Fatalf("finish: %v, %v", code, err)
	}
	res := e.result(t)
	if res.Err != nil || len(res.Steps) != 6 {
		t.Fatalf("session: %+v", res)
	}
	for i, path := range []string{"/0", "/1", "/23", "/24", "/", ""} {
		m := <-d.seen
		op := OpBootstrapWrite
		if i == 4 {
			op = OpBootstrapDiscover
		}
		if i == 5 {
			op = OpBootstrapFinish
		}
		uri := ""
		if m.URI != nil {
			uri = *m.URI
		}
		if m.Operation == nil || *m.Operation != uint64(op) || uri != path {
			t.Fatalf("step %d: %+v", i, m)
		}
		if i < 4 && (m.CT == nil || *m.CT != pct || len(m.Payload) == 0) {
			t.Fatalf("write %d: %+v", i, m)
		}
		want := codes.Changed
		if i == 4 {
			want = codes.Content
		}
		if res.Steps[i].Result != want {
			t.Fatalf("step %d result %v", i, res.Steps[i].Result)
		}
	}
	for path, want := range values {
		got, ok := bc.Get(p(path))
		if !ok || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: got %+v, want %+v", path, got, want)
		}
	}
	links, err := link.Parse(string(res.Steps[4].Payload))
	if err != nil {
		t.Fatal(err)
	}
	got := make(map[string]bool)
	for _, l := range links {
		if got[l.URI] {
			t.Fatalf("duplicate discover link %s", l.URI)
		}
		got[l.URI] = true
		for name, expected := range map[string]map[string]string{
			"/":    {"lwm2m": "1.2"},
			"/0/1": {"ssid": "1", "uri": "mqtt://server_1.example.com"},
			"/1/1": {"ssid": "1"},
		}[l.URI] {
			param, ok := l.Param(name)
			if !ok || param.Value != expected {
				t.Errorf("discover %s %s: %+v, want %q", l.URI, name, param, expected)
			}
		}
	}
	want := map[string]bool{"/": true, "/0/0": true, "/0/1": true, "/1/1": true, "/3/0": true, "/23/0": true, "/23/1": true, "/24/0": true, "/24/1": true}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("discover links: %v, want %v", got, want)
	}
}
