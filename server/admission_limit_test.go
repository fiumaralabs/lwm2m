package server

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/plgd-dev/go-coap/v3/message/codes"
)

// admissionService is a store that asks an admission service: it answers after
// a second, and refuses calls above its own limit, as a 503 does.
type admissionService struct {
	*MemoryStore
	limit       int32
	calls, peak atomic.Int32
}

func (s *admissionService) AddCheckedContext(_ RegisterContext, r *Registration) (*Registration, error) {
	n := s.calls.Add(1)
	defer s.calls.Add(-1)
	for p := s.peak.Load(); n > p && !s.peak.CompareAndSwap(p, n); p = s.peak.Load() {
	}
	if n > s.limit {
		return nil, ErrRegistrationUnavailable
	}
	time.Sleep(time.Second)
	return s.Add(r), nil
}

// 2,000 new devices at 300 per second all register with an admission service
// that takes at most 100 calls at once (review of #1018). The clock is simulated.
func TestMassRegistrationRespectsAdmissionLimit(t *testing.T) {
	for _, tc := range []struct{ configured, devices, want int }{{0, 2000, 64}, {10, 200, 10}} {
		t.Run(fmt.Sprint("limit ", tc.want), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				store := &admissionService{MemoryStore: NewMemoryStore(), limit: 100}
				s := New(Config{Store: store, MaxConcurrentAdmissions: tc.configured})
				defer s.Close()
				var refused atomic.Int32
				var wg sync.WaitGroup
				start := time.Now()
				for i := range tc.devices {
					wg.Go(func() {
						if r := uplink(s, registerMessage(fmt.Sprint("dev-", i))); r.Code != codes.Created {
							refused.Add(1)
						}
					})
					time.Sleep(time.Second / 300)
				}
				wg.Wait()
				t.Logf("%d devices in %v, at most %d calls at once", tc.devices, time.Since(start), store.peak.Load())
				if n := refused.Load(); n != 0 {
					t.Errorf("%d of %d devices refused", n, tc.devices)
				}
				if n := int(store.peak.Load()); n != tc.want {
					t.Errorf("%d admission calls at once, want %d", n, tc.want)
				}
			})
		})
	}
}

// fullServer returns a server whose only slot is taken, until release.
func fullServer(t *testing.T) (s *Server, release func()) {
	s = New(Config{MaxConcurrentAdmissions: 1})
	t.Cleanup(func() { s.Close() })
	if _, ok := s.acquireAdmission(time.Now()); !ok {
		t.Fatal("no free slot")
	}
	return s, s.releaseAdmission
}

// A Register that waits too long gets 5.03, and one that gets its turn in time
// is served. Closing the server ends the wait.
func TestRegisterWaitsForAdmissionWithLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, release := fullServer(t)
		start := time.Now()
		if r := uplink(s, registerMessage("late")); r.Code != codes.ServiceUnavailable || time.Since(start) != 60*time.Second {
			t.Errorf("%v after %v, want 5.03 after 60 s", r.Code, time.Since(start))
		}
		done := make(chan codes.Code)
		register := func() { done <- uplink(s, registerMessage("dev")).Code }
		go register()
		time.Sleep(59 * time.Second)
		release()
		if c := <-done; c != codes.Created {
			t.Errorf("turn after 59 s: %v, want 2.01", c)
		}
		if len(s.admissions) != 0 || len(s.registrationLocks.locks) != 0 {
			t.Errorf("%d slots and %d locks left in use", len(s.admissions), len(s.registrationLocks.locks))
		}

		s.acquireAdmission(time.Now())
		go register()
		synctest.Wait()
		start = time.Now()
		s.Close()
		if c := <-done; c != codes.ServiceUnavailable || time.Since(start) != 0 {
			t.Errorf("server closed: %v after %v, want 5.03 at once", c, time.Since(start))
		}
	})
}

// The time a Register waits for an earlier one of its endpoint counts too, so
// repeated Registers do not wait for the full time one after another.
func TestAdmissionWaitCountsFromArrival(t *testing.T) {
	s, _ := fullServer(t)
	s.admissionWait = time.Second
	start := time.Now()
	var wg sync.WaitGroup
	for range 5 {
		wg.Go(func() {
			if r := uplink(s, registerMessage("dev")); r.Code != codes.ServiceUnavailable {
				t.Errorf("%v, want 5.03", r.Code)
			}
		})
	}
	wg.Wait()
	if took := time.Since(start); took > 3*time.Second {
		t.Errorf("5 Registers of one endpoint waited %v, want about 1 s", took)
	}
}

// The 60 s count from Message.Received, when a binding sets it: time in the
// binding's queue is part of the wait. A Register that is too late has no
// effect, also when there is a free slot, but a repeated one still gets the
// answer of the first.
func TestAdmissionWaitCountsFromReceived(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, release := fullServer(t)
		register := func(ep string, queued time.Duration) (codes.Code, time.Duration) {
			m := registerMessage(ep)
			mid := uint16(7)
			m.MessageID, m.Received = &mid, time.Now().Add(-queued)
			start := time.Now()
			return uplink(s, m).Code, time.Since(start)
		}
		if c, took := register("queued", 50*time.Second); c != codes.ServiceUnavailable || took != 10*time.Second {
			t.Errorf("after 50 s in the queue: %v after %v, want 5.03 after 10 s", c, took)
		}
		release()
		if c, took := register("late", 60*time.Second); c != codes.ServiceUnavailable || took != 0 {
			t.Errorf("after 60 s in the queue: %v after %v, want 5.03 at once", c, took)
		}
		if n := len(s.store.All()); n != 0 {
			t.Errorf("%d registrations, want 0", n)
		}
		if c, _ := register("dev", 59*time.Second); c != codes.Created {
			t.Errorf("after 59 s in the queue: %v, want 2.01", c)
		}
		if c, _ := register("dev", 61*time.Second); c != codes.Created {
			t.Errorf("repeated after 61 s: %v, want the 2.01 of the first", c)
		}
	})
}

// Credentials that are set while a Register waits for its turn apply to it.
func TestCredentialsRecheckedAfterAdmissionWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, release := fullServer(t)
		done := make(chan codes.Code)
		go func() { done <- uplink(s, registerMessage("dev")).Code }()
		synctest.Wait()
		if err := s.Security().Put(SecurityInfo{Endpoint: "dev", PSKIdentity: "id", PSKKey: []byte("0123456789abcdef")}); err != nil {
			t.Fatal(err)
		}
		release()
		if c := <-done; c != codes.BadRequest {
			t.Errorf("NoSec Register of an endpoint with a PSK: %v, want 4.00", c)
		}
	})
}

// Retransmits of a pending Register take no slots of their own, and get the
// answer of the first.
func TestRetransmitsTakeOneAdmissionSlot(t *testing.T) {
	const copies = 32
	release := make(chan struct{})
	free := sync.OnceFunc(func() { close(release) })
	var calls atomic.Int32
	s := New(Config{MaxConcurrentAdmissions: 2, Authorize: func(ep string, _ Identity) bool {
		if ep == "slow" {
			calls.Add(1)
			<-release
		}
		return true
	}})
	defer s.Close()
	var wg sync.WaitGroup
	defer func() { free(); wg.Wait() }()
	mid := uint16(7)
	locations := make([]string, copies)
	for i := range copies {
		wg.Go(func() {
			m := registerMessage("slow")
			m.MessageID = &mid
			if r := uplink(s, m); r.Code == codes.Created {
				locations[i] = r.Location[1]
			}
		})
	}
	users := func() int {
		s.registrationLocks.mu.Lock()
		defer s.registrationLocks.mu.Unlock()
		if e := s.registrationLocks.locks["slow"]; e != nil {
			return e.users
		}
		return 0
	}
	for deadline := time.Now().Add(5 * time.Second); users() < copies || calls.Load() == 0; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%d of %d copies wait for the endpoint", users(), copies)
		}
	}
	other := make(chan codes.Code, 1)
	wg.Go(func() { other <- uplink(s, registerMessage("other")).Code })
	select {
	case c := <-other:
		if c != codes.Created {
			t.Errorf("other device: %v, want 2.01", c)
		}
	case <-time.After(2 * time.Second):
		t.Error("the retransmits of one device keep another from registering")
	}
	free()
	wg.Wait()
	for _, l := range locations {
		if l == "" || l != locations[0] {
			t.Fatalf("locations differ: %q", locations)
		}
	}
	if n := calls.Load(); n != 1 {
		t.Errorf("Authorize called %d times, want 1", n)
	}
}
