package bootstrap

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/security/oscore"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/plgd-dev/go-coap/v3/message"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

// TestETSOSCOREBootstrap uses a simulated UDP client, not physical hardware.
func TestETSOSCOREBootstrap(t *testing.T) {
	h := newHarness(t)
	cp := clientOSCORE("ets")
	if err := h.bs.EnableOSCORE().Put("ets", cp.Reverse()); err != nil {
		t.Fatal(err)
	}
	target := OSCOREConfig{MasterSecret: Bytes("0123456789abcdef"), MasterSalt: Bytes("salt1234"), SenderID: Bytes("device"), RecipientID: Bytes("server")}
	sec := SecurityConfig{URI: "coap://server.example.com", SecurityMode: ModeNoSec, ServerID: u16(1), OSCORE: u16(1)}
	srv := ServerConfig{ShortID: 1, Lifetime: 86400, Binding: "U"}
	cfg := &BootstrapConfig{DiscoverAfterWrites: true, Writes: []Write{
		{Path: p("/0"), Nodes: sec.nodes(p("/0/1"))},
		{Path: p("/21"), Nodes: target.nodes(p("/21/1"))},
		{Path: p("/1"), Nodes: srv.nodes(p("/1/1"))},
	}}
	h.put("ets", cfg)
	bad := cp
	bad.MasterSecret = bytes.Repeat([]byte{0x42}, 16)
	badCtx, err := oscore.New(bad)
	if err != nil {
		t.Fatal(err)
	}
	wrong := testclient.NewOSCORE(testclient.Config{Endpoint: "ets"}, badCtx)
	if err := wrong.Dial(h.udp); err != nil {
		t.Fatal(err)
	}
	short, cancel := context.WithTimeout(h.ctx, 500*time.Millisecond)
	reply, err := wrong.Raw(short, codes.POST, "/bs", []string{"ep=ets"}, nil, nil)
	cancel()
	if err == nil && reply.Code == codes.Changed {
		t.Fatal("wrong key accepted")
	}
	if len(wrong.Requests()) != 0 {
		t.Fatal("wrong key received bootstrap operations")
	}
	_ = wrong.Close()
	select {
	case r := <-h.results:
		t.Fatalf("wrong key started session: %+v", r)
	default:
	}
	b := testclient.NewBootstrap(testclient.Config{Endpoint: "ets", Version: "1.2"})
	b.Set(p("/3/0/0"), lwm2m.String("Open Mobile Alliance"))
	b.Set(p("/0/0/0"), lwm2m.String("coap://bs.example.com"))
	b.Set(p("/0/0/1"), lwm2m.Boolean(true))
	b.Set(p("/0/0/2"), lwm2m.Integer(3))
	b.Set(p("/0/0/17"), lwm2m.Objlnk(21, 0))
	b.Set(p("/21/0/0"), lwm2m.Opaque(cp.MasterSecret))
	b.Set(p("/21/0/1"), lwm2m.Opaque(cp.SenderID))
	b.Set(p("/21/0/2"), lwm2m.Opaque(cp.RecipientID))
	ctx, err := oscore.New(cp)
	if err != nil {
		t.Fatal(err)
	}
	oc := testclient.NewOSCOREOn(b.Client, ctx)
	if err := oc.Dial(h.udp); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = oc.Close() })
	r, err := oc.Raw(h.ctx, codes.POST, "/bs", b.BootstrapQuery(nil), nil, nil)
	if err != nil || r.Code != codes.Unauthorized || !r.Protected || len(r.Echo) == 0 {
		t.Fatalf("freshness: %+v %v", r, err)
	}
	echo := r.Echo
	br, err := b.BootstrapRequestWith(func() (*testclient.Response, error) {
		r, err := oc.Raw(h.ctx, codes.POST, "/bs", b.BootstrapQuery(nil), nil, nil, message.Option{ID: oscore.OptionEcho, Value: echo})
		if err != nil {
			return nil, err
		}
		if !r.Protected {
			t.Error("unprotected bootstrap response")
		}
		return &r.Response, nil
	})
	mustCode(t, br, err, codes.Changed)
	if fin, err := b.WaitFinish(h.ctx); err != nil || fin != codes.Changed {
		t.Fatalf("finish %v: %v", fin, err)
	}
	res := h.result()
	if res.Err != nil {
		t.Fatal(res.Err)
	}
	if got, want := methods(b.Requests()), "PUT /0, PUT /21, PUT /1, GET /, POST /bs"; got != want {
		t.Fatalf("got %q want %q", got, want)
	}
	reqs := b.Requests()
	if a := reqs[3].Accept; a == nil || *a != lwm2m.FormatLinkFormat {
		t.Fatal("discover missing link-format Accept")
	}
	if v, ok := b.Get(p("/0/1/17")); !ok || v.Link != (lwm2m.ObjLink{Object: 21, Instance: 1}) {
		t.Fatalf("OSCORE link %v", v)
	}
	if v, ok := b.Get(p("/0/1/0")); !ok || v.Str != sec.URI {
		t.Fatalf("server URI %v", v)
	}
	for _, path := range []string{"/0/1/1", "/1/1/6"} {
		v, ok := b.Get(p(path))
		if !ok || v.Bool {
			t.Fatalf("%s: %v", path, v)
		}
	}
	for _, s := range res.Steps {
		if s.Code == codes.GET && s.Result != codes.Content || s.Code != codes.GET && s.Result != codes.Changed {
			t.Fatalf("step %+v", s)
		}
	}
	for _, want := range []string{"/", "/0/0", "/0/1", "/1/1", "/3/0", "/21/0", "/21/1"} {
		found := false
		for _, entry := range res.Discover {
			if entry.Path == p(want) {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("discover missing %s: %v", want, res.Discover)
		}
	}
	for path, want := range map[string][]byte{"/21/1/0": target.MasterSecret, "/21/1/1": target.SenderID, "/21/1/2": target.RecipientID, "/21/1/5": target.MasterSalt} {
		v, ok := b.Get(p(path))
		if !ok || !bytes.Equal(v.Bytes, want) {
			t.Fatalf("%s: %v", path, v)
		}
	}
	for path, want := range map[string]int64{"/0/1/2": 3, "/0/1/10": 1, "/1/1/0": 1, "/1/1/1": 86400} {
		v, ok := b.Get(p(path))
		if !ok || v.Int != want {
			t.Fatalf("%s: %v", path, v)
		}
	}
	if v, ok := b.Get(p("/1/1/7")); !ok || v.Str != "U" {
		t.Fatalf("binding %v", v)
	}
}
