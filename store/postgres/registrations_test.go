package postgres_test

import (
	"fmt"
	"net"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/link"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store/postgres"
)

func registrationStore(t *testing.T, db *postgres.DB) server.Store {
	t.Helper()
	p, ok := any(db).(interface{ Registrations() server.Store })
	if !ok {
		t.Fatal("PostgreSQL registration store not implemented")
	}
	return p.Registrations()
}

func TestRegistrationsContract(t *testing.T) {
	db, err := postgres.OpenDB(testDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := registrationStore(t, db)
	a := &server.Registration{ID: "one", Endpoint: "device", Lifetime: time.Hour, Objects: []link.Object{{ID: 3, Instances: []uint16{0}}}}
	if s.Add(a) != nil {
		t.Fatal("unexpected replacement")
	}
	if r, ok := s.ByEndpoint("device"); !ok || r.ID != "one" || !r.HasInstance(3, 0) {
		t.Fatal("endpoint lookup", r, ok)
	}
	b := *a
	b.ID = "two"
	if old := s.Add(&b); old == nil || old.ID != "one" {
		t.Fatal("replacement", old)
	}
	if _, ok := s.ByID("one"); ok {
		t.Fatal("old ID remains")
	}
	b.Binding = "UQ"
	if !s.Update(&b) {
		t.Fatal("update")
	}
	if r, ok := s.ByID("two"); !ok || r.Binding != "UQ" {
		t.Fatal("updated lookup", r, ok)
	}
	if len(s.All()) != 1 {
		t.Fatal("all")
	}
	if _, ok := s.Remove("two"); !ok {
		t.Fatal("remove")
	}
	if _, ok := s.ByEndpoint("device"); ok {
		t.Fatal("endpoint remains")
	}
	if s.Update(&b) {
		t.Fatal("updated missing record")
	}
}

func TestRegistrationsConcurrentReplacement(t *testing.T) {
	db, err := postgres.OpenDB(testDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	stores := []server.Store{registrationStore(t, db), registrationStore(t, db)}
	var wg sync.WaitGroup
	for i, s := range stores {
		wg.Add(1)
		go func(i int, s server.Store) {
			defer wg.Done()
			s.Add(&server.Registration{ID: []string{"first", "second"}[i], Endpoint: "shared"})
		}(i, s)
	}
	wg.Wait()
	if got := stores[0].All(); len(got) != 1 {
		t.Fatalf("concurrent replacements: %v", got)
	}
}

func TestRegistrationsEvictStaleLivePeers(t *testing.T) {
	db, err := postgres.OpenDB(testDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, mode := range []string{"all", "all-removed", "remove", "id", "endpoint", "endpoint-removed", "update", "token"} {
		t.Run(mode, func(t *testing.T) {
			a, b := registrationStore(t, db), registrationStore(t, db)
			old := &server.Registration{ID: mode + "-old", Endpoint: mode}
			a.Add(old)
			if mode == "token" {
				b.Update(&server.Registration{ID: old.ID, Endpoint: old.Endpoint})
			} else if mode == "all-removed" || mode == "endpoint-removed" {
				b.Remove(old.ID)
			} else {
				b.Add(&server.Registration{ID: mode + "-new", Endpoint: mode})
			}
			switch mode {
			case "all", "all-removed":
				a.All()
			case "remove":
				a.Remove(old.ID)
			case "id", "token":
				a.ByID(old.ID)
			case "endpoint", "endpoint-removed":
				a.ByEndpoint(old.Endpoint)
			case "update":
				a.Update(old)
			}
			if n := reflect.ValueOf(a).Elem().FieldByName("live").Len(); n != 0 {
				t.Fatalf("stale live peer cache retains %d entries", n)
			}
		})
	}
}

func TestRegistrationsReconcileManyLivePeers(t *testing.T) {
	db, err := postgres.OpenDB(testDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	a, b := registrationStore(t, db), registrationStore(t, db)
	keep := &server.Registration{ID: "keep", Endpoint: "keep"}
	a.Add(keep)
	for i := 0; i < 100; i++ {
		ep := fmt.Sprintf("device-%d", i)
		old := fmt.Sprintf("old-%d", i)
		a.Add(&server.Registration{ID: old, Endpoint: ep})
		if i%2 == 0 {
			b.Remove(old)
		} else {
			b.Add(&server.Registration{ID: fmt.Sprintf("new-%d", i), Endpoint: ep})
		}
	}
	a.All()
	if n := reflect.ValueOf(a).Elem().FieldByName("live").Len(); n != 1 {
		t.Fatalf("expected one live peer, got %d", n)
	}
	if got, ok := a.ByID(keep.ID); !ok || got != keep {
		t.Fatal("reconciliation discarded current live registration")
	}
}

func TestRegistrationsAddEvictsStaleEndpointPeers(t *testing.T) {
	db, err := postgres.OpenDB(testDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	a, b := registrationStore(t, db), registrationStore(t, db)
	for i := 0; i < 100; i++ {
		ep := fmt.Sprintf("device-%d", i)
		old := &server.Registration{ID: fmt.Sprintf("old-%d", i), Endpoint: ep}
		a.Add(old)
		if i%2 == 0 {
			b.Add(&server.Registration{ID: fmt.Sprintf("other-%d", i), Endpoint: ep})
		} else {
			b.Remove(old.ID)
		}
		current := &server.Registration{ID: fmt.Sprintf("current-%d", i), Endpoint: ep}
		a.Add(current)
	}
	if n := reflect.ValueOf(a).Elem().FieldByName("live").Len(); n != 100 {
		t.Fatalf("expected 100 current live peers, got %d", n)
	}
	for i := 0; i < 100; i++ {
		id := fmt.Sprintf("current-%d", i)
		if _, ok := a.ByID(id); !ok {
			t.Fatalf("current registration %s missing", id)
		}
	}
}

func TestRegistrationsReopen(t *testing.T) {
	dsn := testDSN(t)
	db, err := postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	r := &server.Registration{ID: "saved", Endpoint: "device", Lifetime: time.Hour, Objects: []link.Object{{ID: 3, Instances: []uint16{0, 1}}}, Addr: &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: 5683}}
	registrationStore(t, db).Add(r)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	got, ok := registrationStore(t, db).ByID("saved")
	if !ok || got.Addr == nil || got.Addr.Network() != r.Addr.Network() || got.Addr.String() != r.Addr.String() || got.Peer() != nil {
		t.Fatalf("reopen address or peer: %#v", got)
	}
	got.Addr = nil
	r.Addr = nil
	if !reflect.DeepEqual(got, r) {
		t.Fatalf("reopen: got %#v, want %#v", got, r)
	}
}
