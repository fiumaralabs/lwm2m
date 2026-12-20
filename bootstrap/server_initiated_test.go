package bootstrap

import (
	"context"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/fiumaralabs/lwm2m/transport/coap"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

func TestServerInitiatedRejectsUnknownAndClosed(t *testing.T) {
	h := newHarness(t)
	h.put("known", c1("coaps://example.com", "id", "secret"))
	peer := &fakePeer{id: nosec(), fn: func(_ context.Context, _ int, m *server.Message) (*server.Message, error) {
		return answer(m), nil
	}}
	if err := h.bs.StartServerInitiated(peer, "unknown"); err == nil {
		t.Fatal("unknown endpoint accepted")
	}
	if err := h.bs.Close(); err != nil {
		t.Fatal(err)
	}
	if err := h.bs.StartServerInitiated(peer, "known"); err == nil {
		t.Fatal("closed server accepted session")
	}
	peer.mu.Lock()
	defer peer.mu.Unlock()
	if peer.n != 0 {
		t.Fatalf("sent %d requests", peer.n)
	}
	select {
	case result := <-h.results:
		t.Fatalf("unexpected result %+v", result)
	default:
	}
}

func TestServerInitiatedWithoutBootstrapRequest(t *testing.T) {
	const ep = "legacy-client"
	h := newHarness(t)
	dm := server.New(server.Config{RequestTimeout: 5 * time.Second})
	t.Cleanup(func() { _ = dm.Close() })
	transport := coap.New(dm)
	t.Cleanup(func() { _ = transport.Close() })
	addr, err := transport.ListenUDP("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	h.put(ep, &BootstrapConfig{Security: map[uint16]SecurityConfig{0: {URI: "coap://" + addr.String(), SecurityMode: ModeNoSec, ServerID: u16(1)}}, Servers: map[uint16]ServerConfig{0: {ShortID: 1, Lifetime: 86400, Binding: "U"}}, ToDelete: []string{"/0", "/1"}})
	c := h.client(ep, testclient.Config{Version: "1.0"})
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if err := c.Dial(addr.String()); err != nil {
		t.Fatal(err)
	}
	r, err := c.Register(h.ctx)
	mustCode(t, r, err, codes.Created)
	reg, ok := dm.Store().ByEndpoint(ep)
	if !ok || reg.Peer() == nil {
		t.Fatal("no registered peer")
	}
	// Enter the simulator's bootstrap mode without sending a network request.
	_, err = c.BootstrapRequestWith(func() (*testclient.Response, error) { return &testclient.Response{Code: codes.Changed}, nil })
	if err != nil {
		t.Fatal(err)
	}
	if err := h.bs.StartServerInitiated(reg.Peer(), ep); err != nil {
		t.Fatal(err)
	}
	result := h.result()
	if result.Err != nil {
		t.Fatalf("result %+v, requests %v", result, methods(c.Requests()))
	}
	fin, err := c.WaitFinish(h.ctx)
	if err != nil || fin != codes.Changed {
		t.Fatalf("finish %v: %v", fin, err)
	}
	if result.Endpoint != ep || len(result.Query) != 0 {
		t.Fatalf("result %+v", result)
	}
	wantCodes := []codes.Code{codes.Deleted, codes.Deleted, codes.Changed, codes.Changed, codes.Changed}
	if len(result.Steps) != len(wantCodes) {
		t.Fatalf("steps %+v", result.Steps)
	}
	for i, want := range wantCodes {
		if result.Steps[i].Result != want {
			t.Errorf("step %d: got %v, want %v", i, result.Steps[i].Result, want)
		}
	}
	if got, want := methods(c.Requests()), "DELETE /0, DELETE /1, PUT /0/0, PUT /1/0, POST /bs"; got != want {
		t.Fatalf("requests %q, want %q", got, want)
	}
	for path, want := range map[string]lwm2m.Value{"/0/0/0": lwm2m.String("coap://" + addr.String()), "/0/0/10": lwm2m.Integer(1), "/1/0/1": lwm2m.Integer(86400)} {
		if got, ok := c.Get(p(path)); !ok || !got.Equal(want) {
			t.Errorf("%s = %v, present %v", path, got, ok)
		}
	}
}
