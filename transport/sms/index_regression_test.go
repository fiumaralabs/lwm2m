package sms

import (
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/security/oscore"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/transport/coap"
	"github.com/plgd-dev/go-coap/v3/message"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

type countingRegistrations struct {
	*server.MemoryStore
	calls atomic.Int64
}

func (s *countingRegistrations) All() []*server.Registration {
	s.calls.Add(1)
	return s.MemoryStore.All()
}

func indexedFixture(tb testing.TB) (*countingRegistrations, *Binding) {
	tb.Helper()
	store := &countingRegistrations{MemoryStore: server.NewMemoryStore()}
	srv := server.New(server.Config{Store: store})
	tb.Cleanup(func() { _ = srv.Close() })
	o := coap.New(srv).EnableOSCORE()
	for _, ep := range []string{"one", "two"} {
		if err := o.Put(ep, oscore.Params{MasterSecret: []byte("0123456789abcdef"), SenderID: []byte("a"), RecipientID: []byte(ep)}); err != nil {
			tb.Fatal(err)
		}
	}
	return store, New(Config{Server: srv, OSCORE: o})
}

func TestOSCOREContextColdLookupNeverScans(t *testing.T) {
	store, binding := indexedFixture(t)
	r := &server.Registration{ID: "1", Endpoint: "one", SMS: "+31 6-1234"}
	store.Add(r)
	check := func(number string, want bool) {
		t.Helper()
		binding.hints = nil
		_, ok := binding.oscoreContext(number)
		if ok != want {
			t.Errorf("lookup %s: got %v, want %v", number, ok, want)
		}
		if n := store.calls.Load(); n != 0 {
			t.Errorf("lookup %s called All %d times", number, n)
			store.calls.Store(0)
		}
	}
	check("3161234", true)
	changed := *r
	changed.SMS = "3169999"
	store.Update(&changed)
	check("3161234", false)
	check("3169999", true)
	store.Remove("1")
	check("3169999", false)
}

func TestOSCOREContextDuplicateNumberFindsContext(t *testing.T) {
	store, binding := indexedFixture(t)
	store.Add(&server.Registration{ID: "1", Endpoint: "no-context", SMS: "12345"})
	store.Add(&server.Registration{ID: "2", Endpoint: "one", SMS: "12345"})
	for i := 0; i < 100; i++ {
		if _, ok := binding.oscoreContext("12345"); !ok {
			t.Fatal("registered context missed for duplicate number")
		}
	}
}

func TestOSCOREContextHintAvoidsScan(t *testing.T) {
	store, binding := indexedFixture(t)
	store.Add(&server.Registration{ID: "1", Endpoint: "one", SMS: "+31 6-1234"})
	if _, ok := binding.oscoreContext("3161234"); !ok {
		t.Fatal("first lookup missed")
	}
	store.calls.Store(0)
	if _, ok := binding.oscoreContext("3161234"); !ok {
		t.Fatal("cached lookup missed")
	}
	if n := store.calls.Load(); n != 0 {
		t.Fatalf("cached lookup scanned %d times", n)
	}
}

func TestOSCOREContextDirectMutations(t *testing.T) {
	store, binding := indexedFixture(t)
	one := &server.Registration{ID: "1", Endpoint: "one", SMS: "+31 6-1234"}
	two := &server.Registration{ID: "2", Endpoint: "two", SMS: "3165678"}
	store.Add(one)
	store.Add(two)
	ctxOne, ok := binding.oscoreContext("3161234")
	if !ok {
		t.Fatal("one missing")
	}
	ctxTwo, ok := binding.oscoreContext("3165678")
	if !ok || ctxOne == ctxTwo {
		t.Fatal("two missing or same context")
	}
	changed := *one
	changed.SMS = "3169999"
	if !store.Update(&changed) {
		t.Fatal("update failed")
	}
	if _, ok := binding.oscoreContext("3161234"); ok {
		t.Fatal("old number still present")
	}
	if got, ok := binding.oscoreContext("3169999"); !ok || got != ctxOne {
		t.Fatal("new number missed")
	}
	moved := *two
	moved.SMS = "3161234"
	if !store.Update(&moved) {
		t.Fatal("move failed")
	}
	if got, ok := binding.oscoreContext("3161234"); !ok || got != ctxTwo {
		t.Fatal("number mapped to wrong endpoint")
	}
	store.Remove("2")
	if _, ok := binding.oscoreContext("3161234"); ok {
		t.Fatal("removed number still present")
	}
	expired := changed
	expired.Lifetime = time.Second
	expired.LastUpdate = time.Now().Add(-2 * time.Second)
	if !store.Update(&expired) {
		t.Fatal("expiry update failed")
	}
	if _, ok := binding.oscoreContext("3169999"); ok {
		t.Fatal("expired registration still present")
	}
}

func TestOSCOREContextRegistrationLifecycle(t *testing.T) {
	s := newSMSOSCORE(t, nil, nil, nil)
	s.registerFresh(t)
	if _, ok := s.b.oscoreContext(msisdn); !ok {
		t.Fatal("registered number missing")
	}
	reg, ok := s.srv.Store().ByEndpoint("osc")
	if !ok {
		t.Fatal("registration missing")
	}
	request := func(code codes.Code, query string) {
		t.Helper()
		opts := path(t, "/rd/"+reg.ID)
		if query != "" {
			opts = append(opts, message.Option{ID: message.URIQuery, Value: []byte(query)})
		}
		plain := message.Message{Code: code, Token: []byte{3, 4}, Options: opts}
		prot, exchange, err := s.cli.ProtectRequest(plain)
		if err != nil {
			t.Fatal(err)
		}
		s.mid++
		prot.Type, prot.MessageID = message.Confirmable, int32(s.mid)
		s.deliver(t, prot)
		response, err := s.cli.UnprotectResponse(s.next(t), exchange)
		if err != nil {
			t.Fatal(err)
		}
		if response.Code != codes.Changed && response.Code != codes.Deleted {
			t.Fatalf("unexpected response %v", response.Code)
		}
	}
	request(codes.POST, "sms=998877")
	if _, ok := s.b.oscoreContext(msisdn); ok {
		t.Fatal("old number still present")
	}
	if _, ok := s.b.oscoreContext("998877"); !ok {
		t.Fatal("updated number missing")
	}
	request(codes.DELETE, "")
	if _, ok := s.b.oscoreContext("998877"); ok {
		t.Fatal("deregistered number still present")
	}
}

func BenchmarkOSCOREContextLookup(b *testing.B) {
	for _, n := range []int{100, 10000} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			store, binding := indexedFixture(b)
			for i := 0; i < n; i++ {
				id := fmt.Sprint(i)
				store.Add(&server.Registration{ID: id, Endpoint: "device" + id, SMS: fmt.Sprint(i + 1000000)})
			}
			store.Add(&server.Registration{ID: "target", Endpoint: "one", SMS: "999999999"})
			if _, ok := binding.oscoreContext("999999999"); !ok {
				b.Fatal("warm lookup missed")
			}
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if _, ok := binding.oscoreContext("999999999"); !ok {
					b.Fatal("lookup missed")
				}
			}
		})
	}
}
