package mqtt

import (
	"sync/atomic"
	"testing"

	"github.com/fiumaralabs/lwm2m/server"
)

type downRegistrations struct {
	server.Store
	server.CheckedStore
	down atomic.Bool
}

func (s *downRegistrations) ByEndpointChecked(ep string) (*server.Registration, bool, error) {
	if s.down.Load() {
		return nil, false, server.ErrRegistrationUnavailable
	}
	return s.CheckedStore.ByEndpointChecked(ep)
}

func (s *downRegistrations) ByEndpoint(ep string) (*server.Registration, bool) {
	r, ok, _ := s.ByEndpointChecked(ep)
	return r, ok
}

// A registration that cannot be looked up is not gone: 404 would make the
// device register again (#1039).
func TestUpdateLookupFailure(t *testing.T) {
	m := server.NewMemoryStore()
	regs := &downRegistrations{Store: m, CheckedStore: server.Checked(m)}
	srv := server.New(server.Config{Store: regs})
	defer srv.Close()
	addr := startBroker(t, nil)
	b, err := New(srv, Config{Broker: "mqtt://" + addr})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	c := newClient(t, addr, "lwm2m/rd/"+ep)
	c.register(t)
	regs.down.Store(true)
	for _, op := range []uint64{OpUpdate, OpDeregister} {
		if r := c.call(&Message{Operation: u64(op)}); *r.Result != 503 {
			t.Errorf("operation %d = %d, want 503", op, *r.Result)
		}
	}
	regs.down.Store(false)
	if r := c.call(&Message{Operation: u64(OpUpdate)}); *r.Result != 204 {
		t.Errorf("Update after the outage = %d, want 204", *r.Result)
	}
}
