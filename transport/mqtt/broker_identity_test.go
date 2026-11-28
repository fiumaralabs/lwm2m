package mqtt

import (
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/server"
)

func TestBrokerRegistrationIdentity(t *testing.T) {
	for _, trust := range []bool{false, true} {
		t.Run(map[bool]string{false: "default", true: "trusted"}[trust], func(t *testing.T) {
			e := newEnv(t, "tenant", func(c *Config) { c.TrustBrokerACL = trust })
			c := newClient(t, e.addr, e.b.Topic("device01"))
			c.register(t)
			reg, ok := e.srv.Store().ByEndpoint("device01")
			if !ok {
				t.Fatal("missing registration")
			}
			mode := server.ModeNoSec
			if trust {
				mode = server.ModeBroker
			}
			if reg.Identity.Mode != mode {
				t.Fatalf("identity: %+v", reg.Identity)
			}
			if trust && reg.Identity.BrokerPrincipal != "device01" {
				t.Fatalf("principal: %+v", reg.Identity)
			}
		})
	}
}

// contextStore models the registration admission boundary.
type contextStore struct {
	*server.MemoryStore
	contexts chan server.RegisterContext
}

func (s *contextStore) AddCheckedContext(c server.RegisterContext, r *server.Registration) (*server.Registration, error) {
	s.contexts <- c
	return s.MemoryStore.Add(r), nil
}

func TestBrokerRegistrationAdmissionContext(t *testing.T) {
	store := &contextStore{MemoryStore: server.NewMemoryStore(), contexts: make(chan server.RegisterContext, 1)}
	srv := server.New(server.Config{Store: store})
	t.Cleanup(func() { _ = srv.Close() })
	addr := startBroker(t, nil)
	b, err := New(srv, Config{Broker: "mqtt://" + addr, TrustBrokerACL: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.Close)
	c := newClient(t, addr, b.Topic("device01"))
	c.register(t)
	select {
	case got := <-store.contexts:
		if got.Identity.Mode != server.ModeBroker || got.Identity.BrokerPrincipal != "device01" {
			t.Fatalf("admission identity: %+v", got.Identity)
		}
	case <-time.After(time.Second):
		t.Fatal("admission did not receive registration")
	}
}
