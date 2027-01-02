package coap

import (
	"context"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/server"
	"github.com/plgd-dev/go-coap/v3/message"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

// One device, or a slow store, must not hold up the others (#976, design
// §2.5), and shutdown waits for what is running (§2.9). Plain UDP only.

// latencies has d send n Updates and returns how long each took, sorted.
func (h *harness) latencies(t *testing.T, d *rawPeer, n int) []time.Duration {
	t.Helper()
	path := "rd/" + mustReg(t, h, d.ep).ID
	var l []time.Duration
	for range n {
		start := time.Now()
		if r := d.exchange(d.request(codes.POST, path, nil)); r.Code != codes.Changed {
			t.Fatalf("update: %v", r)
		}
		l = append(l, time.Since(start))
	}
	slices.Sort(l)
	return l
}

// checkLatency allows for a loaded test machine; a blocked server takes
// seconds, or forever.
func checkLatency(t *testing.T, l []time.Duration) {
	t.Helper()
	t.Logf("median %v, maximum %v", l[len(l)/2], l[len(l)-1])
	if l[len(l)/2] > 100*time.Millisecond || l[len(l)-1] > 2*time.Second {
		t.Errorf("median %v, maximum %v; want at most 100 ms and 2 s", l[len(l)/2], l[len(l)-1])
	}
}

// A device whose handler is stuck and that keeps sending, and one that floods
// the server with requests, do not slow down another one.
func TestBusyDevicesDoNotSlowOthers(t *testing.T) {
	t.Parallel()
	held := newHold()
	defer held.open()
	h := newHarness(t, func(c *server.Config) {
		c.OnSendPersist = func(server.SendReceived) error { held.wait(); return nil }
	})
	stuck, flood, other := h.rawPeer(t, "stuck", false), h.rawPeer(t, "flood", false), h.rawPeer(t, "other", false)
	for _, d := range []*rawPeer{stuck, flood, other} {
		d.register(d.ep)
	}
	stuck.send(stuck.sendRequest(message.Confirmable, 1))
	held.waiting(t, 1)
	ctx, stop := context.WithCancel(h.ctx)
	var wg sync.WaitGroup
	wg.Go(func() {
		for ctx.Err() == nil {
			time.Sleep(time.Millisecond) // more would overflow the socket, not the server
			for range 2 {
				_ = flood.write(flood.request(codes.GET, "nothing", nil))
				_ = stuck.write(stuck.request(codes.GET, "nothing", nil))
			}
		}
	})
	defer wg.Wait()
	defer stop()
	checkLatency(t, h.latencies(t, other, 200))
}

// slowSecurity holds up lookups of endpoints that start with "slow".
type slowSecurity struct {
	server.SecurityStore
	*hold
}

func (s slowSecurity) ByEndpoint(ep string) (server.SecurityInfo, bool) {
	if strings.HasPrefix(ep, "slow") {
		s.wait()
	}
	return s.SecurityStore.ByEndpoint(ep)
}

// stuckRegisters has 300 devices send a Register that hangs, which is more
// than the lean path has workers for. Meanwhile a registered device is served
// as usual, and the 300 are registered once the store answers again. waiting
// is how many must be in the store at the same time. With read the server also
// asks the registered device something.
func stuckRegisters(t *testing.T, h *harness, held *hold, waiting int, read bool) {
	t.Helper()
	d := h.rawPeer(t, "raw", false)
	d.register("raw")
	const n = 300
	slow, reqs := make([]*rawPeer, n), make([]message.Message, n)
	for i := range slow {
		slow[i] = h.rawPeer(t, fmt.Sprintf("slow-%d", i), false)
		reqs[i] = slow[i].request(codes.POST, "rd", []byte("</3/0>"), registerQuery(slow[i].ep)...)
		slow[i].send(reqs[i])
	}
	held.waiting(t, waiting)
	l := h.latencies(t, d, 50)
	for range 10 {
		if !read {
			break
		}
		start := time.Now()
		h.mustAnswer(t, d)
		if took := time.Since(start); took > 2*time.Second {
			t.Errorf("Read took %v", took)
		}
	}
	held.open()
	for i := range slow {
		if r := slow[i].exchange(reqs[i]); r.Code != codes.Created {
			t.Errorf("%s: %v, want 2.01", slow[i].ep, r)
		}
	}
	checkLatency(t, l)
}

func TestSlowLookupsDoNotBlockRegisteredDevices(t *testing.T) { slowLookups(t, false) }
func TestReadDuringSlowLookups(t *testing.T)                  { slowLookups(t, true) }

func slowLookups(t *testing.T, read bool) {
	t.Parallel()
	held := newHold()
	defer held.open()
	h := newHarness(t, func(c *server.Config) { c.Security = slowSecurity{server.NewMemorySecurityStore(), held} })
	stuckRegisters(t, h, held, 64, read) // the lean path's share for Registers
}

// As above, with the Registers held up later: in Authorize, as in the
// admission service or the registration store.
func TestSlowAdmissionDoesNotBlockRegisteredDevices(t *testing.T) { slowAdmission(t, false) }
func TestReadDuringSlowAdmission(t *testing.T)                    { slowAdmission(t, true) }

func slowAdmission(t *testing.T, read bool) {
	held := newHold()
	defer held.open()
	h := newHarness(t, func(c *server.Config) {
		c.Authorize = func(ep string, _ server.Identity) bool {
			if strings.HasPrefix(ep, "slow") {
				held.wait()
			}
			return true
		}
	})
	stuckRegisters(t, h, held, 32, read)
}

// Shutdown while devices are being served: Close waits for the running
// handlers, each finishes with its effect, nothing new starts, and no goroutine
// is left. Not parallel: it counts the goroutines of the process.
func TestUDPShutdownUnderLoad(t *testing.T) { shutdownUnderLoad(t, false) }

// Requests that wait for a device fail at once.
func TestUDPShutdownEndsRequests(t *testing.T) { shutdownUnderLoad(t, true) }

func shutdownUnderLoad(t *testing.T, read bool) {
	before := runtime.NumGoroutine()
	held := newHold()
	defer held.open()
	h := newHarness(t, func(c *server.Config) {
		c.RequestTimeout = 15 * time.Second
		c.OnSendPersist = func(server.SendReceived) error { held.wait(); return nil }
	})
	const n = 50
	devices, reads := make([]*rawPeer, n), []<-chan error{}
	for i := range devices {
		d := h.rawPeer(t, fmt.Sprintf("dev-%d", i), false)
		d.register(d.ep)
		devices[i] = d
		if read {
			reads = append(reads, h.readAsync(d.ep))
			d.mustRecv("Read request")
		}
		d.send(d.sendRequest(message.Confirmable, i))
	}
	held.waiting(t, n)
	closed := make(chan error, 1)
	go func() { closed <- h.b.Close() }()
	for i, r := range reads {
		select {
		case err := <-r:
			if err == nil {
				t.Errorf("Read %d succeeded without an answer", i)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("Read %d still waits after the listener closed", i)
		}
	}
	if !eventually(func() bool { h.b.mu.Lock(); defer h.b.mu.Unlock(); return h.b.closed }) {
		t.Fatal("not closing")
	}
	for i, d := range devices {
		_ = d.write(d.sendRequest(message.Confirmable, 1000+i)) // the socket may be closed
	}
	select {
	case err := <-closed:
		t.Fatalf("Close returned (%v) with handlers running", err)
	case <-time.After(100 * time.Millisecond):
	}
	held.open()
	select {
	case err := <-closed:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not return")
	}
	got := h.effects()
	for i := range n {
		if got[fmt.Sprint("value ", i)] != 1 || got[fmt.Sprint("value ", 1000+i)] != 0 {
			t.Errorf("device %d: %d Sends finished, %d started after Close; want 1 and 0", i, got[fmt.Sprint("value ", i)], got[fmt.Sprint("value ", 1000+i)])
		}
	}
	_ = h.srv.Close()
	if !eventually(func() bool { return runtime.NumGoroutine() <= before+2 }) {
		t.Errorf("%d goroutines left of %d devices", runtime.NumGoroutine()-before, n)
	}
}
