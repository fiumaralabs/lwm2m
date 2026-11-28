package server_test

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

func TestObserveCompositeGateway(t *testing.T) {
	h := newHarness(t)
	gw := gatewayClient(h, "gw")
	gw.SetOverride(func(r testclient.Request) (codes.Code, *lwm2m.ContentFormat, []byte, bool) {
		if r.Path == "/25" {
			return 0, nil, nil, false
		}
		cf := lwm2m.FormatSenMLJSON
		return codes.Content, &cf, []byte(`[{"n":"/d01/3/0/0","vs":"Acme"}]`), true
	})
	f := lwm2m.FormatSenMLJSON
	paths := []lwm2m.Path{p("/3/0/0"), p("/3/0/1")}
	ob, r, err := h.srv.ObserveCompositeWithPrefix(h.ctx, "gw", paths, server.CompositeOptions{Format: &f}, "d01")
	if err != nil || ob == nil || r == nil || !r.Success() || r.DecodeErr != nil || len(r.Nodes) != 1 || r.Nodes[0].Prefix != "d01" {
		t.Fatalf("observe: ob=%+v response=%+v err=%v", ob, r, err)
	}
	first, _ := gw.LastRequest()
	if first.Code != server.CodeFETCH || first.Path != "/" || first.Observe == nil || *first.Observe != 0 || !strings.Contains(string(first.Body), "/d01/3/0/0") || !strings.Contains(string(first.Body), "/d01/3/0/1") {
		t.Fatalf("request: %+v body=%s", first, first.Body)
	}
	if ob.Prefix != "d01" {
		t.Fatalf("prefix: %q", ob.Prefix)
	}
	if _, err := gw.NotifyRaw(h.ctx, first.Token, f, []byte(`[{"n":"/3/0/0","vs":"Changed"}]`)); err != nil {
		t.Fatal(err)
	}
	n := notification(t, h, ob)
	if n.Response.DecodeErr != nil || len(n.Response.Nodes) != 1 || n.Response.Nodes[0].Prefix != "d01" {
		t.Fatalf("notification: %+v", n.Response)
	}
	if _, err = h.srv.CancelObservation(h.ctx, ob, true); err != nil {
		t.Fatal(err)
	}
	cancel, _ := gw.LastRequest()
	if cancel.Observe == nil || *cancel.Observe != 1 || !bytes.Equal(first.Body, cancel.Body) || !bytes.Equal(first.Token, cancel.Token) {
		t.Fatalf("cancel: %+v", cancel)
	}
	if _, _, err = h.srv.ObserveCompositeWithPrefix(h.ctx, "gw", paths, server.CompositeOptions{}, "unknown"); !errors.Is(err, server.ErrBadRequest) {
		t.Fatalf("unknown: %v", err)
	}
	last, _ := gw.LastRequest()
	if last.Path != "/25" {
		t.Fatalf("unknown sent: %+v", last)
	}
}
