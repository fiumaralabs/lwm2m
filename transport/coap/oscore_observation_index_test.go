package coap

import (
	"context"
	"fmt"
	"net"
	"testing"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

type observationIndexPeer struct{ o *OSCORE }

func (p *observationIndexPeer) Identity() server.Identity { return server.Identity{} }
func (p *observationIndexPeer) RemoteAddr() net.Addr {
	return &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 5683}
}
func (p *observationIndexPeer) Binding() string { return "U" }
func (p *observationIndexPeer) Exchange(_ context.Context, req *server.Message) (*server.Message, error) {
	p.o.bindObservation(req.Token, nil, nil)
	return &server.Message{Code: codes.Content}, nil
}

func TestOSCOREObservationCleanupBounded(t *testing.T) {
	s := server.New(server.Config{})
	defer s.Close()
	b := New(s)
	defer b.Close()
	o := b.EnableOSCORE()
	peer := &observationIndexPeer{o: o}
	resp, after := s.HandleUplink(peer, &server.Message{Code: codes.POST, Path: "/rd", Query: []string{"ep=obs", "lt=600", "lwm2m=1.1"}, Payload: []byte("</3/0>")})
	after()
	if resp == nil || resp.Code != codes.Created {
		t.Fatalf("register: %+v", resp)
	}
	const n = 64
	for i := 0; i < n; i++ {
		ob, resp, err := s.Observe(context.Background(), "obs", lwm2m.MustParsePath("/3/0/9"), server.ObserveOptions{})
		if err != nil || ob == nil || resp == nil || !resp.Success() {
			t.Fatalf("observe: %v %+v", err, resp)
		}
	}
	for _, ob := range s.Observations("obs") {
		if _, err := s.CancelObservation(context.Background(), ob, false); err != nil {
			t.Fatal(err)
		}
	}
	if len(o.obs) != n {
		t.Fatalf("setup: got %d bindings, want %d", len(o.obs), n)
	}
	calls := 0
	o.knownObservation = func(token []byte) bool {
		calls++
		return s.KnownObservation(token)
	}
	o.bindObservation([]byte("new"), nil, nil)
	if calls > 2 {
		t.Fatalf("KnownObservation called %d times, want at most 2", calls)
	}
	if len(o.obs) < n-2 {
		t.Fatalf("binding swept %d ended observations, want bounded cleanup", n+1-len(o.obs))
	}
	for i := 0; i < n*2; i++ {
		o.bindObservation([]byte(fmt.Sprintf("extra-%d", i)), nil, nil)
	}
	if len(o.obs) > 4 {
		t.Fatalf("ended bindings not reclaimed: %d", len(o.obs))
	}
}
