package coap

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/server"
	"github.com/plgd-dev/go-coap/v3/message"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

// Requests for one endpoint name or location must not hold up other devices
// (#976, design §2.5; #1036). Both transports have to pass these.

// commitStore takes a while to store a registration, and can hang for an
// endpoint.
type commitStore struct {
	server.Store
	commit time.Duration
	hangs  func(ep string) bool
	*hold

	mu           sync.Mutex
	running, max map[string]int // commits at the same time, per endpoint
}

func (s *commitStore) Add(r *server.Registration) *server.Registration {
	s.mu.Lock()
	s.running[r.Endpoint]++
	s.max[r.Endpoint] = max(s.max[r.Endpoint], s.running[r.Endpoint])
	s.mu.Unlock()
	defer func() { s.mu.Lock(); s.running[r.Endpoint]--; s.mu.Unlock() }()
	if s.hangs != nil && s.hangs(r.Endpoint) {
		s.wait()
	}
	time.Sleep(s.commit)
	return s.Store.Add(r)
}

// flood sends a Register for ep 1,000 times a second, each from a port of its
// own, until the returned function is called.
func (h *harness) flood(t *testing.T, ep string) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(h.ctx)
	var wg sync.WaitGroup
	peers := make([]*rawPeer, 200) // each sends again every 200 ms, as a new message
	for i := range peers {
		peers[i] = h.newPeer(t, ep)
	}
	wg.Go(func() {
		start := time.Now()
		for n := 0; ctx.Err() == nil; n++ {
			d := peers[n%len(peers)]
			_ = d.write(d.request(codes.POST, "rd", []byte("</3/0>"), registerQuery(ep)...))
			time.Sleep(time.Until(start.Add(time.Duration(n) * time.Millisecond)))
		}
	})
	return func() { cancel(); wg.Wait() }
}

// onFirstTry has n devices send a request at intervals of 100 ms, and returns
// how long each waited for the answer to that one transmission, sorted.
func onFirstTry(t *testing.T, n int, want codes.Code, device func(i int) (*rawPeer, message.Message)) []time.Duration {
	t.Helper()
	l := make([]time.Duration, n)
	var wg sync.WaitGroup
	for i := range n {
		d, m := device(i)
		wg.Go(func() {
			start := time.Now()
			if err := d.write(m); err != nil {
				t.Error(err)
			}
			buf := make([]byte, 2048)
			_ = d.conn.SetReadDeadline(start.Add(3 * time.Second))
			k, err := d.conn.Read(buf)
			if l[i] = time.Since(start); err != nil || k < 4 || codes.Code(buf[1]) != want {
				t.Errorf("%s: no %v to the first transmission (%v)", d.ep, want, err)
			}
		})
		time.Sleep(100 * time.Millisecond)
	}
	wg.Wait()
	slices.Sort(l)
	return l
}

func registration(d *rawPeer) message.Message {
	return d.request(codes.POST, "rd", []byte("</3/0>"), registerQuery(d.ep)...)
}

// A flood of Registers for one name, from many addresses, does not delay the
// Registers of 20 other devices. Nor does it when that name's commit hangs.
func TestBusyNameDoesNotDelayOtherRegisters(t *testing.T) {
	for _, hangs := range []bool{false, true} {
		t.Run(fmt.Sprintf("hangs=%v", hangs), func(t *testing.T) {
			st := &commitStore{Store: server.NewMemoryStore(), commit: 5 * time.Millisecond, hold: newHold(),
				running: map[string]int{}, max: map[string]int{}}
			defer st.open()
			if hangs {
				st.hangs = func(ep string) bool { return ep == "busy" }
			}
			h := newHarness(t, func(c *server.Config) { c.Store = st })
			stop := h.flood(t, "busy")
			defer stop()
			time.Sleep(2 * time.Second)
			checkLatency(t, onFirstTry(t, 20, codes.Created, func(i int) (*rawPeer, message.Message) {
				d := h.newPeer(t, fmt.Sprint("other-", i))
				return d, registration(d)
			}))
			st.mu.Lock()
			defer st.mu.Unlock()
			if st.max["busy"] != 1 {
				t.Errorf("%d commits for the busy name at the same time, want 1", st.max["busy"])
			}
		})
	}
}

// 300 Updates for one location from other addresses, while a Register for that
// endpoint hangs, do not delay an Update of a device whose registration is on
// another address since a restart. Nor do 300 Registers that wait for
// admission.
func TestBusyLocationDoesNotDelayOtherUpdates(t *testing.T) {
	for _, tc := range []struct {
		name string
		send func(d *rawPeer, location string) message.Message
	}{
		{"updates", func(d *rawPeer, location string) message.Message {
			return d.request(codes.POST, "rd/"+location, nil)
		}},
		{"registers", func(d *rawPeer, _ string) message.Message { return registration(d) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first := newHarness(t)
			busy := first.newPeer(t, "busy")
			busy.register("busy")
			returning := make([]*rawPeer, 20)
			for i := range returning {
				returning[i] = first.movablePeer(t, fmt.Sprint("returning-", i))
				returning[i].register(returning[i].ep)
			}

			// The next process has the registrations, but no peers.
			held := newHold()
			defer held.open()
			h := newHarness(t, func(c *server.Config) {
				c.Store = first.srv.Store()
				c.Authorize = func(ep string, _ server.Identity) bool {
					if ep == "busy" || strings.HasPrefix(ep, "slow") {
						held.wait()
					}
					return true
				}
			})
			again := h.newPeer(t, "busy")
			again.send(registration(again))
			held.waiting(t, 1)
			location := mustReg(t, first, "busy").ID
			for i := range 300 {
				d := h.newPeer(t, fmt.Sprint("slow-", i))
				d.send(tc.send(d, location))
			}
			time.Sleep(200 * time.Millisecond)
			checkLatency(t, onFirstTry(t, len(returning), codes.Changed, func(i int) (*rawPeer, message.Message) {
				d := returning[i]
				d = h.sameAddress(t, d)
				return d, d.request(codes.POST, "rd/"+mustReg(t, first, d.ep).ID, nil)
			}))
		})
	}
}

// movablePeer is a peer that sameAddress can take to another server.
func (h *harness) movablePeer(t *testing.T, ep string) *rawPeer {
	t.Helper()
	d := h.newPeer(t, ep)
	_ = d.conn.Close()
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	d.conn = &movableConn{UDPConn: conn}
	return h.sameAddress(t, d)
}

// sameAddress is d as a client of h: from the same port, since a NoSec
// registration belongs to an address. The socket stays open: once closed,
// another process can take its port.
func (h *harness) sameAddress(t *testing.T, d *rawPeer) *rawPeer {
	t.Helper()
	to, err := net.ResolveUDPAddr("udp", h.addr)
	if err != nil {
		t.Fatal(err)
	}
	conn := &movableConn{UDPConn: d.conn.(*movableConn).UDPConn, to: to}
	return &rawPeer{t: t, ep: d.ep, conn: conn, mid: d.mid + 100}
}

// movableConn is an unconnected socket that sends to one address.
type movableConn struct {
	*net.UDPConn
	to *net.UDPAddr
}

func (c *movableConn) Write(b []byte) (int, error) { return c.WriteToUDP(b, c.to) }

// As many Registers run at once as Config.MaxConcurrentAdmissions says.
func TestConcurrentRegisters(t *testing.T) {
	for _, limit := range []int{2, 100} {
		t.Run(fmt.Sprint(limit), func(t *testing.T) {
			held := newHold()
			defer held.open()
			var running, most atomic.Int64
			h := newHarness(t, func(c *server.Config) {
				c.MaxConcurrentAdmissions = limit
				c.Authorize = func(string, server.Identity) bool {
					n := running.Add(1)
					defer running.Add(-1)
					for m := most.Load(); n > m && !most.CompareAndSwap(m, n); m = most.Load() {
					}
					held.wait()
					return true
				}
			})
			var devices []*rawPeer
			for i := range limit + 20 {
				d := h.newPeer(t, fmt.Sprint("dev-", i))
				d.send(registration(d))
				devices = append(devices, d)
			}
			held.waiting(t, limit)
			time.Sleep(100 * time.Millisecond)
			if n := most.Load(); n != int64(limit) {
				t.Errorf("%d Registers at once, want %d", n, limit)
			}
			held.open()
			for _, d := range devices {
				if r := d.mustRecv("Register response"); r.Code != codes.Created {
					t.Errorf("%s: %v", d.ep, r)
				}
			}
			if n := most.Load(); n != int64(limit) {
				t.Errorf("%d Registers at once, want %d", n, limit)
			}
		})
	}
}

// Copies of a waiting Register take no place in the line of its name.
// The ones that find the line full leave no trace: sent again, each is handled.
func TestLeanLineOfAName(t *testing.T) {
	st := &commitStore{Store: server.NewMemoryStore(), hold: newHold(), running: map[string]int{}, max: map[string]int{},
		hangs: func(ep string) bool { return ep == "busy" }}
	defer st.open()
	h := onTransport(t, UDPLean, func(c *server.Config) { c.Store = st })
	var copies, refused atomic.Int64
	h.b.onDuplicate = func() { copies.Add(1) }
	h.b.onRefused = func(string) { refused.Add(1) }
	h.listenOn(t, "127.0.0.1:0")
	var l []*rawPeer
	var reqs []message.Message
	for i := range 8 {
		d := h.newPeer(t, "busy")
		m := registration(d)
		l, reqs = append(l, d), append(reqs, m)
		for range 3 {
			d.send(m)
		}
		if i == 0 {
			st.waiting(t, 1)
		}
		// The next device sends once all three are handled: with several readers,
		// its Register could otherwise get a place before this one (#1099).
		// 1 device runs and 4 wait, each with 2 copies; the others are refused.
		wantCopies, wantRefused := int64(min(i+1, 5)*2), int64(max(0, i-4)*3)
		if !eventually(func() bool { return copies.Load() == wantCopies && refused.Load() == wantRefused }) {
			t.Fatalf("device %d: %d copies and %d refused, want %d and %d", i, copies.Load(), refused.Load(), wantCopies, wantRefused)
		}
	}
	st.open()
	for i, d := range l[:5] {
		if r := d.mustRecv("Register response"); r.Code != codes.Created {
			t.Errorf("device %d: %v", i, r)
		}
	}
	for i, d := range l[5:] {
		d.silent(50 * time.Millisecond)
		d.send(reqs[5+i])
		if r := d.mustRecv("response to the retransmission"); r.Code != codes.Created {
			t.Errorf("device %d: %v", 5+i, r)
		}
	}
}

// With every worker stuck, readers still answer pings and repeat replies.
func TestLeanReadersWithAllWorkersStuck(t *testing.T) {
	held := newHold()
	defer held.open()
	h := onTransport(t, UDPLean, func(c *server.Config) {
		c.MaxConcurrentAdmissions = 1
		c.OnSendPersist = func(server.SendReceived) error { held.wait(); return nil }
	})
	d := h.rawPeer(t, "raw", false)
	m := registration(d)
	d.send(m)
	first := d.mustRecv("Register response")
	const workers = 1 + 192
	var l []*rawPeer
	for i := range workers + 10 {
		s := h.newPeer(t, fmt.Sprint("dev-", i))
		s.register(s.ep)
		l = append(l, s)
	}
	for i, s := range l {
		s.send(s.sendRequest(message.Confirmable, i))
	}
	held.waiting(t, workers)
	if n := len(held.entered); n != 0 {
		t.Errorf("%d more than %d handlers run", n, workers)
	}
	d.silent(50 * time.Millisecond)
	d.send(m)
	if r := d.mustRecv("repeated reply"); !bytes.Equal(r.Token, first.Token) || r.Code != first.Code {
		t.Errorf("copy answered with %v, want %v", r, first)
	}
	d.send(message.Message{Type: message.Confirmable, Code: codes.Empty, MessageID: 77})
	if r := d.mustRecv("Reset"); r.Type != message.Reset || r.MessageID != 77 {
		t.Errorf("ping answered with %v", r)
	}
}
