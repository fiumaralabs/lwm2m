package server

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/plgd-dev/go-coap/v3/message/codes"
)

func registerMessage(ep string) *Message {
	return &Message{Code: codes.POST, Path: "/rd", Query: []string{"ep=" + ep, "lt=600", "lwm2m=1.1"}, Payload: []byte("</3/0>")}
}

// uplink handles m as a transport does, reply and events included.
func uplink(s *Server, m *Message) *Message {
	resp, after := s.HandleUplink(exchangePeer{addr: "192.0.2.1"}, m)
	after()
	return resp
}

// slowAddStore holds up the commit of endpoints that start with "slow", as an
// admission service does.
type slowAddStore struct {
	*MemoryStore
	wait func(ep string)
}

func (s slowAddStore) AddCheckedContext(c RegisterContext, r *Registration) (*Registration, error) {
	s.wait(c.Endpoint)
	return s.Add(r), nil
}

// Registers that hang in Authorize or in the store, and those that wait for
// their turn behind them, do not hold up the Updates and De-registers of other
// endpoints (#1010).
func TestSlowRegistersDoNotBlockOtherEndpoints(t *testing.T) {
	const slow, admitted, fleet = 300, DefaultMaxConcurrentAdmissions, 200
	for _, where := range []string{"authorize", "store"} {
		t.Run(where, func(t *testing.T) {
			release := make(chan struct{})
			free := sync.OnceFunc(func() { close(release) })
			var waiting atomic.Int32
			wait := func(ep string) {
				if strings.HasPrefix(ep, "slow") {
					waiting.Add(1)
					<-release
				}
			}
			cfg := Config{Authorize: func(ep string, _ Identity) bool { wait(ep); return true }}
			if where == "store" {
				cfg = Config{Store: slowAddStore{NewMemoryStore(), wait}}
			}
			s := New(cfg)
			defer s.Close()
			var registers, others sync.WaitGroup
			defer func() { free(); registers.Wait(); others.Wait() }()

			paths := make([]string, fleet)
			for i := range paths {
				paths[i] = "/rd/" + uplink(s, registerMessage(fmt.Sprintf("dev-%d", i))).Location[1]
			}
			for i := range slow {
				registers.Go(func() {
					if r := uplink(s, registerMessage(fmt.Sprintf("slow-%d", i))); r.Code != codes.Created {
						t.Errorf("slow-%d: %v, want 2.01", i, r.Code)
					}
				})
			}
			pending := func() int {
				s.registrationLocks.mu.Lock()
				defer s.registrationLocks.mu.Unlock()
				return len(s.registrationLocks.locks)
			}
			for deadline := time.Now().Add(5 * time.Second); waiting.Load() < admitted || pending() < slow; time.Sleep(time.Millisecond) {
				if time.Now().After(deadline) {
					t.Errorf("%d Registers hang and %d are pending, want %d and %d", waiting.Load(), pending(), admitted, slow)
					break
				}
			}

			latency := make(chan time.Duration, fleet)
			for _, path := range paths {
				others.Go(func() {
					start := time.Now()
					if r := uplink(s, &Message{Code: codes.POST, Path: path}); r.Code != codes.Changed {
						t.Errorf("Update: %v, want 2.04", r.Code)
					}
					if r := uplink(s, &Message{Code: codes.DELETE, Path: path}); r.Code != codes.Deleted {
						t.Errorf("De-register: %v, want 2.02", r.Code)
					}
					latency <- time.Since(start)
				})
			}
			var took []time.Duration
			timeout := time.After(2 * time.Second)
			for range fleet {
				select {
				case l := <-latency:
					took = append(took, l)
				case <-timeout:
					t.Fatalf("%d of %d registered devices are blocked by the slow Registers", fleet-len(took), fleet)
				}
			}
			slices.Sort(took)
			t.Logf("Update and De-register: median %v, maximum %v", took[fleet/2], took[fleet-1])
			if n := waiting.Load(); n != admitted {
				t.Errorf("%d Registers hang at the same time, want %d", n, admitted)
			}
		})
	}
}

// The map of locks holds only endpoints in use, and its locks exclude each other
// also while entries come and go.
func TestEndpointLocksAreRemoved(t *testing.T) {
	var l endpointLocks
	const endpoints, workers, rounds = 4, 16, 2000
	var held [endpoints]int // the race detector and the sum check the exclusion
	var wg sync.WaitGroup
	for w := range workers {
		wg.Go(func() {
			for i := range rounds {
				n := (w + i) % endpoints
				unlock := l.lock(fmt.Sprint("shared-", n))
				held[n]++
				unlock()
				l.lock(fmt.Sprint("own-", w, "-", i))()
			}
		})
	}
	wg.Wait()
	total := 0
	for _, n := range held {
		total += n
	}
	if total != workers*rounds {
		t.Errorf("%d of %d changes kept: the lock does not exclude", total, workers*rounds)
	}
	if len(l.locks) != 0 {
		t.Errorf("%d locks left after the last unlock, want 0", len(l.locks))
	}

	// Rejected and accepted requests both release theirs.
	s := New(Config{Authorize: func(ep string, _ Identity) bool { return ep != "refused" }})
	defer s.Close()
	uplink(s, registerMessage("refused"))
	for i := range 100 {
		path := "/rd/" + uplink(s, registerMessage(fmt.Sprint("dev-", i))).Location[1]
		uplink(s, &Message{Code: codes.POST, Path: path})
		uplink(s, &Message{Code: codes.DELETE, Path: path})
	}
	if n := len(s.registrationLocks.locks); n != 0 {
		t.Errorf("%d locks left with no request in progress, want 0", n)
	}
}

// overlapStore fails the test when two changes of one endpoint overlap, and
// records which registrations ended.
type overlapStore struct {
	*MemoryStore
	t    *testing.T
	busy atomic.Int32
}

func (s *overlapStore) enter() func() {
	if s.busy.Add(1) != 1 {
		s.t.Error("two registration changes of one endpoint overlap")
	}
	time.Sleep(10 * time.Microsecond) // let the other goroutine run into it
	return func() { s.busy.Add(-1) }
}

func (s *overlapStore) AddCheckedContext(_ RegisterContext, r *Registration) (*Registration, error) {
	defer s.enter()()
	return s.Add(r), nil
}

func (s *overlapStore) Update(r *Registration) bool {
	defer s.enter()()
	return s.MemoryStore.Update(r)
}

// Remove is also the expiry sweep's, which does not take the endpoint's lock:
// the store decides whether the sweep or the Register ends a registration.
func (s *overlapStore) Remove(id string) (*Registration, bool) {
	if r, ok := s.ByID(id); ok && r.Lifetime != time.Second {
		defer s.enter()()
	}
	return s.MemoryStore.Remove(id)
}

// Changes of one endpoint stay serialised: they never overlap in the store,
// every registration but the last ends exactly once, and only the last one
// has state left.
func TestSameEndpointChangesAreSerialised(t *testing.T) {
	const rounds = 500
	for _, tc := range []struct {
		name  string
		first string // lifetime of the registration both race over
		other func(s *Server, id string) *Message
	}{
		{"two Registers", "lt=600", func(s *Server, _ string) *Message { return uplink(s, registerMessage("node")) }},
		{"Register and De-register", "lt=600", func(s *Server, id string) *Message {
			return uplink(s, &Message{Code: codes.DELETE, Path: "/rd/" + id})
		}},
		{"Register and Update", "lt=600", func(s *Server, id string) *Message {
			return uplink(s, &Message{Code: codes.POST, Path: "/rd/" + id})
		}},
		{"Register and expiry", "lt=1", func(s *Server, _ string) *Message { s.expireNow(); return nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var now atomic.Int64
			var mu sync.Mutex
			started, ended := map[string]int{}, map[string]int{}
			store := &overlapStore{MemoryStore: NewMemoryStore(), t: t}
			s := New(Config{
				Store:       store,
				ExpiryCheck: time.Hour, // the test sweeps
				Now:         func() time.Time { return time.Unix(now.Load(), 0) },
				OnEvent: func(e Event) {
					mu.Lock()
					defer mu.Unlock()
					switch e := e.(type) {
					case Registered:
						started[e.Registration.ID]++
						if e.Replaced != nil {
							ended[e.Replaced.ID]++
						}
					case Deregistered:
						ended[e.Registration.ID]++
					}
				},
			})
			defer s.Close()
			for range rounds {
				m := registerMessage("node")
				m.Query[1] = tc.first
				old := uplink(s, m).Location[1]
				s.obs.add(&Observation{RegistrationID: old, token: []byte(old)})
				now.Add(2) // past lt=1

				var wg sync.WaitGroup
				start := make(chan struct{})
				var reg, other *Message
				wg.Go(func() { <-start; reg = uplink(s, registerMessage("node")) })
				wg.Go(func() { <-start; other = tc.other(s, old) })
				close(start)
				wg.Wait()

				if reg.Code != codes.Created {
					t.Fatalf("Register: %v, want 2.01", reg.Code)
				}
				live := store.All()
				if len(live) != 1 {
					t.Fatalf("%d registrations left, want 1", len(live))
				}
				last := live[0].ID
				if last != reg.Location[1] && (other == nil || len(other.Location) != 2 || last != other.Location[1]) {
					t.Fatalf("registration %s is not one that was just acknowledged", last)
				}
				if n := len(s.obs.forRegistration(old)); n != 0 {
					t.Fatalf("%d observations of the ended registration left", n)
				}
				states := 0
				s.modelStates.Range(func(id, _ any) bool {
					states++
					if id != last {
						t.Errorf("state of ended registration %v left", id)
					}
					return true
				})
				if states != 1 {
					t.Fatalf("state of %d registrations, want 1", states)
				}
				mu.Lock()
				for id, n := range started {
					want := 1
					if id == last {
						want = 0
					}
					if n != 1 || ended[id] != want {
						t.Errorf("registration %s started %d times and ended %d times, want 1 and %d", id, n, ended[id], want)
					}
				}
				clear(started)
				clear(ended)
				started[last] = 1
				mu.Unlock()
				if t.Failed() {
					return
				}
			}
		})
	}
}

// BenchmarkRegister measures Registers of a fleet, one after another and from
// many devices at once.
func BenchmarkRegister(b *testing.B) {
	const fleet = 10000
	msgs := make([]*Message, fleet)
	for i := range msgs {
		msgs[i] = registerMessage(fmt.Sprintf("urn:dev:%d", i))
	}
	b.Run("serial", func(b *testing.B) {
		s := New(Config{})
		defer s.Close()
		b.ReportAllocs()
		for i := range b.N {
			uplink(s, msgs[i%fleet])
		}
	})
	b.Run("parallel", func(b *testing.B) {
		s := New(Config{})
		defer s.Close()
		var next atomic.Int64
		b.ReportAllocs()
		b.RunParallel(func(pb *testing.PB) {
			for pb.Next() {
				uplink(s, msgs[int(next.Add(1))%fleet])
			}
		})
	})
}
