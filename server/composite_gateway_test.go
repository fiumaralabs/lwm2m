package server_test

import (
	"testing"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/codec"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

func TestGatewayWriteCompositeFormats(t *testing.T) {
	h := newHarness(t)
	gw := h.device(testclient.Config{Endpoint: "gw", Version: "1.2"})
	gw.Set(p("/25/0/0"), lwm2m.String("device"))
	gw.Set(p("/25/0/1"), lwm2m.String("d01"))
	mustCode(mustRegister(h, gw))
	gw.SetOverride(func(r testclient.Request) (codes.Code, *lwm2m.ContentFormat, []byte, bool) {
		if r.Path == "/25" {
			return 0, nil, nil, false
		}
		return codes.Changed, nil, nil, true
	})
	for _, f := range []lwm2m.ContentFormat{lwm2m.FormatSenMLCBOR, lwm2m.FormatLwM2MCBOR} {
		nodes := []lwm2m.Node{lwm2m.ValueNode(p("/1/0/1"), lwm2m.Integer(42))}
		_, err := h.srv.WriteCompositeWithPrefix(h.ctx, "gw", nodes, &f, "d01")
		if err != nil {
			t.Fatal(err)
		}
		req, _ := gw.LastRequest()
		c, err := codec.For(f)
		if err != nil {
			t.Fatal(err)
		}
		got, err := c.Decode(lwm2m.Root, req.Body, nil)
		if err != nil || len(got) != 1 || got[0].Prefix != "d01" || got[0].Path != p("/1/0/1") {
			t.Fatalf("format %v decoded %v: %v", f, got, err)
		}
		if nodes[0].Prefix != "" {
			t.Fatal("input mutated")
		}
	}
}
