package coapudp

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/plgd-dev/go-coap/v3/message"
	"github.com/plgd-dev/go-coap/v3/message/codes"
	"github.com/plgd-dev/go-coap/v3/udp/coder"
)

func init() { Poison = true }

// rig is a listener without sockets or timer, in a synctest bubble. A POST is a
// Register with its payload as the name, and registers its peer if that is not
// empty; a DELETE ends the registration.
type rig struct {
	*Listener
	t *testing.T

	mu         sync.Mutex
	sent       map[route][][]byte
	served     []string // payloads
	refused    []string
	duplicates int
	registered map[*Peer]bool
	block      chan struct{} // if set, handlers wait for it
	reply      int           // payload size
	after      func()
}

func newRig(t *testing.T, change func(*Config)) *rig {
	r := &rig{t: t, sent: map[route][][]byte{}, registered: map[*Peer]bool{}, after: func() {}}
	cfg := Config{
		MaxUnregistered: 1000, Registers: 64, Idle: 30 * time.Second,
		NewPeer: func(*Peer) any { return nil },
		Registered: func(p *Peer) bool {
			r.mu.Lock()
			defer r.mu.Unlock()
			return r.registered[p]
		},
		Observed: func(token []byte) bool { return string(token) == "obs" },
		Classify: func(m *message.Message) (bool, string) {
			return m.Code == codes.POST, string(m.Payload)
		},
		Serve:     r.handle,
		Duplicate: func() { r.mu.Lock(); r.duplicates++; r.mu.Unlock() },
		Refused:   func(why string) { r.mu.Lock(); r.refused = append(r.refused, why); r.mu.Unlock() },
	}
	if change != nil {
		change(&cfg)
	}
	r.Listener = newListener(cfg)
	r.send = func(_ *socket, b []byte, to route, _ []byte) error {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.sent[to] = append(r.sent[to], bytes.Clone(b))
		return nil
	}
	return r
}

func (r *rig) handle(p *Peer, m *message.Message, _ time.Time) (message.Message, func()) {
	r.mu.Lock()
	r.served = append(r.served, string(m.Payload))
	block, n, after := r.block, r.reply, r.after
	r.mu.Unlock()
	if block != nil {
		<-block
	}
	out := message.Message{Code: codes.Content, Payload: bytes.Repeat([]byte{1}, n)}
	if m.Code == codes.POST || m.Code == codes.DELETE {
		r.mu.Lock()
		r.registered[p] = m.Code == codes.POST
		r.mu.Unlock()
		p.RegistrationChanged()
		out.Code = codes.Changed
	}
	return out, after
}

func datagram(t *testing.T, typ message.Type, code codes.Code, mid int, payload string, opts ...message.Option) []byte {
	t.Helper()
	m := message.Message{Type: typ, Code: code, MessageID: int32(mid), Token: []byte("tok"), Payload: []byte(payload), Options: opts}
	size, err := coder.DefaultCoder.Size(m)
	if err != nil {
		t.Fatal(err)
	}
	b := make([]byte, size)
	if _, err := coder.DefaultCoder.Encode(m, b); err != nil {
		t.Fatal(err)
	}
	return b
}

// con sends a CON from address i, waits, and returns what was sent back for it.
func (r *rig) con(i int, code codes.Code, mid int, payload string, opts ...message.Option) []byte {
	r.t.Helper()
	return r.raw(i, datagram(r.t, message.Confirmable, code, mid, payload, opts...))
}

func (r *rig) raw(i int, b []byte) []byte {
	r.mu.Lock()
	n := len(r.sent[at(i)])
	r.mu.Unlock()
	r.receive(nil, b, at(i))
	synctest.Wait()
	r.mu.Lock()
	defer r.mu.Unlock()
	switch l := r.sent[at(i)][n:]; len(l) {
	case 0:
		return nil
	case 1:
		return l[0]
	default:
		r.t.Fatalf("%d datagrams sent for one", len(l))
		return nil
	}
}

func (r *rig) end() {
	r.Stop()
	if err := r.Wait(); err != nil {
		r.t.Error(err)
	}
}

func inRig(t *testing.T, change func(*Config), f func(r *rig)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, change)
		defer r.end()
		f(r)
	})
}

// Any number of options fits, whatever buffer the message starts with.
func TestTaskDecode(t *testing.T) {
	var opts message.Options
	for range 100 {
		opts = append(opts, message.Option{ID: message.URIQuery, Value: []byte("q")})
	}
	b := datagram(t, message.Confirmable, codes.GET, 1, "", opts...)
	for _, q := range []*task{newTask(b), {received: received{b: b}}} {
		if err := q.decode(); err != nil || len(q.msg.Options) != len(opts) {
			t.Errorf("%d options, %v; want %d", len(q.msg.Options), err, len(opts))
		}
	}
}

// What is answered or ignored without a peer.
func TestListenerStateless(t *testing.T) {
	inRig(t, nil, func(r *rig) {
		block1 := message.Option{ID: message.Block1, Value: []byte{8}}
		oscore := message.Option{ID: optOSCORE, Value: []byte{1}}
		notif := func(typ message.Type, token string) []byte {
			b := datagram(t, typ, codes.Content, 7, "")
			return append(append(b[:0:0], b[0]&0xf0|byte(len(token)), b[1], b[2], b[3]), token...)
		}
		for _, tc := range []struct {
			name string
			in   []byte
			want string // type and code, or nothing
		}{
			{"short", []byte{0x40, 1, 0}, ""},
			{"version 2", []byte{0x80, 1, 0, 7}, ""},
			{"ping", []byte{0x40, 0, 0, 7}, "Reset 0"},
			{"empty NON", []byte{0x50, 0, 0, 7}, ""},
			{"ACK", []byte{0x60, 0, 0, 7}, ""},
			{"Reset", []byte{0x70, 0, 0, 7}, ""},
			{"malformed CON", []byte{0x40, 1, 0, 7, 0xff}, "Reset 0"},
			{"malformed NON", []byte{0x50, 1, 0, 7, 0xff}, ""},
			{"reserved class", []byte{0x40, 0x25, 0, 7}, "Reset 0"},
			{"unknown CON notification", notif(message.Confirmable, "x"), "Reset 0"},
			{"unknown NON notification", notif(message.NonConfirmable, "x"), "Reset 0"},
			{"known notification", notif(message.Confirmable, "obs"), ""},
			{"Block1", datagram(t, message.Confirmable, codes.PUT, 7, "", block1), "Acknowledgement 130"},
			{"Block1 NON", datagram(t, message.NonConfirmable, codes.PUT, 7, "", block1), ""},
			{"OSCORE", datagram(t, message.Confirmable, codes.POST, 7, "", oscore), "Acknowledgement 130"},
			{"OSCORE NON", datagram(t, message.NonConfirmable, codes.POST, 7, "", oscore), ""},
			{"OSCORE notification", datagram(t, message.Confirmable, codes.Content, 7, "", oscore), ""},
		} {
			out, got := r.raw(1, tc.in), ""
			if out != nil {
				got = fmt.Sprintf("%v %d", message.Type(out[0]>>4&3), out[1])
				if out[2] != 0 || out[3] != 7 {
					t.Errorf("%s: message ID %x", tc.name, out[2:4])
				}
			}
			if got != tc.want {
				t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
			}
			if len(out) > len(tc.in) {
				t.Errorf("%s: %d bytes in, %d out", tc.name, len(tc.in), len(out))
			}
		}
		if r.Peers() != 0 || len(r.served) != 0 {
			t.Errorf("%d peers, served %q", r.Peers(), r.served)
		}
	})
}

// A copy gets the same bytes, and nothing while the first is being handled.
func TestListenerDuplicate(t *testing.T) {
	inRig(t, nil, func(r *rig) {
		r.block = make(chan struct{})
		if b := r.con(1, codes.GET, 5, "q"); b != nil {
			t.Fatalf("answered %x before the handler is done", b)
		}
		if b := r.con(1, codes.GET, 5, "q"); b != nil {
			t.Errorf("a copy of a request in progress got %x", b)
		}
		close(r.block)
		synctest.Wait()
		r.block = nil
		first := r.sent[at(1)]
		if len(first) != 1 {
			t.Fatalf("%d replies, want 1", len(first))
		}
		if b := r.con(1, codes.GET, 5, "q"); !bytes.Equal(b, first[0]) {
			t.Errorf("copy got %x, want %x", b, first[0])
		}
		if b := r.con(2, codes.GET, 5, "other"); b == nil {
			t.Error("the same message ID from another address was not answered")
		}
		if want := []string{"q", "other"}; !slices.Equal(r.served, want) || r.duplicates != 2 {
			t.Errorf("served %q with %d duplicates, want %q with 2", r.served, r.duplicates, want)
		}
		r.consistent(t)
	})
}

// A NON gets a NON with a message ID of ours.
func TestListenerNON(t *testing.T) {
	inRig(t, nil, func(r *rig) {
		a := r.raw(1, datagram(t, message.NonConfirmable, codes.GET, 5, ""))
		b := r.raw(1, datagram(t, message.NonConfirmable, codes.GET, 50, ""))
		if len(a) < 7 || len(b) < 7 || a[0]>>4&3 != 1 || string(a[4:7]) != "tok" ||
			binary.BigEndian.Uint16(b[2:]) != binary.BigEndian.Uint16(a[2:])+1 {
			t.Errorf("replies %x and %x", a, b)
		}
	})
}

// The follow-up actions of a request come after its reply (GEN-10).
func TestListenerReplyFirst(t *testing.T) {
	inRig(t, nil, func(r *rig) {
		replies := -1
		r.after = func() { r.mu.Lock(); replies = len(r.sent[at(1)]); r.mu.Unlock() }
		r.con(1, codes.GET, 1, "")
		if replies != 1 {
			t.Errorf("%d replies sent before the follow-up actions, want 1", replies)
		}
	})
}

// A Register counts as one from any peer. What else a peer sends depends on
// whether it is registered.
func TestListenerClasses(t *testing.T) {
	inRig(t, nil, func(r *rig) {
		r.con(1, codes.POST, 1, "dev")
		r.block = make(chan struct{})
		defer close(r.block)
		for i, tc := range []struct {
			peer int
			code codes.Code
			want [classes]int
		}{
			{1, codes.GET, [classes]int{established: 1}},
			{2, codes.GET, [classes]int{established: 1, fresh: 1}},
			{3, codes.POST, [classes]int{established: 1, fresh: 1, admission: 1}},
		} {
			r.con(tc.peer, tc.code, 2, "x")
			r.queue.mu.Lock()
			if r.queue.running != tc.want {
				t.Errorf("step %d: running %v, want %v", i, r.queue.running, tc.want)
			}
			r.queue.mu.Unlock()
		}
		r.con(1, codes.POST, 3, "dev") // waits behind the GET of its peer
		r.queue.mu.Lock()
		defer r.queue.mu.Unlock()
		if r.queue.waiting[admission] != 1 {
			t.Errorf("waiting %v, want a Register of the registered peer", r.queue.waiting)
		}
	})
}

// A request never runs on a peer that was dropped: a Register would succeed on
// one that is not in the table.
func TestListenerNotOnDroppedPeer(t *testing.T) {
	var gone atomic.Int64
	r := newRig(t, func(c *Config) {
		c.MaxUnregistered = 2
		c.Serve = func(p *Peer, _ *message.Message, _ time.Time) (message.Message, func()) {
			if p.Gone() {
				gone.Add(1)
			}
			return message.Message{Code: codes.NotFound}, func() {}
		}
	})
	r.send = func(*socket, []byte, route, []byte) error { return nil }
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Go(func() {
			for i := range 5000 {
				q := newTask(datagram(t, message.Confirmable, codes.GET, i*8+g, ""))
				if err := q.decode(); err != nil {
					t.Error(err)
					return
				}
				r.request(nil, q, at(i%3))
			}
		})
	}
	wg.Wait()
	r.end()
	if n := gone.Load(); n != 0 {
		t.Errorf("%d requests were handled on a dropped peer", n)
	}
}

// A request that does not fit leaves nothing behind, so a retransmission is
// handled once there is room.
func TestListenerFullQueue(t *testing.T) {
	inRig(t, nil, func(r *rig) {
		r.block = make(chan struct{})
		for i := range 5 {
			r.con(i, codes.POST, 1, "busy")
		}
		if b := r.con(9, codes.POST, 1, "busy"); b != nil {
			t.Errorf("got %x, want silence", b)
		}
		if !slices.Equal(r.refused, []string{string(nameFull)}) {
			t.Errorf("refused %q", r.refused)
		}
		close(r.block)
		synctest.Wait()
		r.block = nil
		if b := r.con(9, codes.POST, 1, "busy"); b == nil {
			t.Error("the retransmission was not answered")
		}
		if len(r.served) != 6 || r.duplicates != 0 {
			t.Errorf("served %d with %d duplicates, want 6 and 0", len(r.served), r.duplicates)
		}
		r.consistent(t)
	})
}

// The limit drops the longest idle peer, never a busy or registered one.
func TestListenerPeerLimit(t *testing.T) {
	inRig(t, func(c *Config) { c.MaxUnregistered = 2 }, func(r *rig) {
		r.con(1, codes.POST, 1, "dev")
		r.con(2, codes.GET, 1, "")
		r.con(3, codes.GET, 1, "")
		r.con(2, codes.GET, 2, "") // 3 is now idle for longest
		r.con(4, codes.GET, 1, "")
		for i, want := range map[int]bool{1: true, 2: true, 3: false, 4: true} {
			if got := r.peers.get(at(i)) != nil; got != want {
				t.Errorf("peer %d kept: %v, want %v", i, got, want)
			}
		}
		r.block = make(chan struct{})
		r.con(2, codes.GET, 3, "")
		r.con(4, codes.GET, 2, "")
		if b := r.con(5, codes.GET, 1, ""); b != nil || !slices.Equal(r.refused, []string{string(peersFull)}) {
			t.Errorf("with two busy peers: %x, refused %q", b, r.refused)
		}
		close(r.block)
		synctest.Wait()
		r.block = nil
		if r.con(5, codes.GET, 1, "") == nil {
			t.Error("not admitted once the others are idle")
		}
		r.consistent(t)
	})
}

// An idle peer goes after the idle time, or after the lifetime if a request of
// it had an effect. A registered one stays.
func TestListenerIdle(t *testing.T) {
	inRig(t, nil, func(r *rig) {
		r.con(1, codes.POST, 1, "dev")
		r.con(2, codes.GET, 1, "") // 2.05 counts as an effect
		r.con(3, codes.POST, 1, "gone")
		r.con(3, codes.DELETE, 2, "")
		r.block = make(chan struct{})
		r.con(4, codes.GET, 1, "")
		check := func(what string, want ...int) {
			t.Helper()
			r.sweepAll()
			var got []int
			for i := 1; i <= 4; i++ {
				if r.peers.get(at(i)) != nil {
					got = append(got, i)
				}
			}
			if !slices.Equal(got, want) {
				t.Errorf("%s: peers %v, want %v", what, got, want)
			}
		}
		time.Sleep(31 * time.Second)
		check("after the idle time", 1, 2, 3, 4)
		time.Sleep(220 * time.Second)
		check("after the lifetime, one still busy", 1, 4)
		close(r.block)
		synctest.Wait()
		r.block = nil
		check("just after the slow handler", 1, 4)
		time.Sleep(250 * time.Second)
		check("at the end", 1)
		r.consistent(t)
	})
}

// Under memory pressure replies go first. Without any left, a message is
// refused; it is not handled without being remembered.
func TestListenerMemory(t *testing.T) {
	inRig(t, func(c *Config) { c.memory = [2]int64{100 << 10, 50 << 10} }, func(r *rig) {
		r.reply = 1000
		n := 0
		for i := range 900 {
			before := len(r.served)
			b := r.con(i, codes.GET, 1, "")
			if served := len(r.served) > before; served != (b != nil) {
				t.Fatalf("message %d: served %v, answered %v", i, served, b != nil)
			} else if served {
				n++
			}
			for part := range r.memory.used {
				if u := r.memory.used[part].Load(); u > r.cfg.memory[part] {
					t.Fatalf("message %d: %d bytes in part %d", i, u, part)
				}
			}
		}
		if want := (50 << 10) / (minIDs * idSize); n != want {
			t.Errorf("%d requests handled, want %d: as many as there is room for IDs", n, want)
		}
		if !slices.Contains(r.refused, string(memoryFull)) {
			t.Error("nothing refused for lack of memory")
		}
		served := len(r.served)
		if b := r.con(0, codes.GET, 1, ""); b != nil || len(r.served) != served {
			t.Errorf("a copy whose reply was dropped got %x", b)
		}
		if r.refused[len(r.refused)-1] != string(noReply) {
			t.Errorf("last refusal %q, want %q", r.refused[len(r.refused)-1], noReply)
		}
		r.consistent(t)
	})
}

// A device that registers, and one that leaves, move their memory along.
func TestListenerRegistrationMovesMemory(t *testing.T) {
	inRig(t, nil, func(r *rig) {
		r.con(1, codes.GET, 1, "")
		r.con(1, codes.POST, 2, "dev")
		r.consistent(t)
		if n := r.memory.used[unregisteredPart].Load(); n != 0 {
			t.Errorf("%d bytes still count as unregistered", n)
		}
		r.con(1, codes.DELETE, 3, "")
		r.consistent(t)
	})
}

// Wait waits for a running handler, its reply and its follow-up action. Queued
// messages get no answer.
func TestListenerStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, nil)
		r.block = make(chan struct{})
		done := false
		r.after = func() { time.Sleep(time.Second); done = true }
		r.con(1, codes.GET, 1, "running")
		r.con(1, codes.GET, 2, "queued")
		r.Stop()
		if b := r.con(2, codes.GET, 1, "late"); b != nil {
			t.Errorf("after Stop: %x", b)
		}
		time.AfterFunc(time.Minute, func() { close(r.block) })
		if err := r.Wait(); err != nil {
			t.Error(err)
		}
		if !done || len(r.sent[at(1)]) != 1 || !slices.Equal(r.served, []string{"running"}) {
			t.Errorf("follow-up done: %v, %d replies, served %q", done, len(r.sent[at(1)]), r.served)
		}
		if len(r.refused) != 0 {
			t.Errorf("refused %q during shutdown", r.refused)
		}
	})
}

// Over real sockets, many devices at once, with the race detector.
func TestListenerManyDevices(t *testing.T) {
	r := newRig(t, nil)
	cfg := r.cfg
	l, err := Listen("127.0.0.1:0", cfg)
	if err != nil {
		t.Fatal(err)
	}
	port := netip.MustParseAddrPort(l.Addr().String()).Port()
	var wg sync.WaitGroup
	for d := range 50 {
		c := dial(t, "127.0.0.1", port)
		wg.Go(func() {
			b := make([]byte, 2000)
			for mid := range 20 {
				code, name := codes.GET, ""
				switch mid {
				case 0:
					code, name = codes.POST, fmt.Sprint("dev", d)
				case 19:
					code = codes.DELETE
				}
				q := datagram(t, message.Confirmable, code, mid, name)
				for try := 0; ; try++ {
					_, _ = c.Write(q)
					_ = c.SetReadDeadline(time.Now().Add(time.Second))
					if n, err := c.Read(b); err == nil && n >= 7 && int(b[3]) == mid {
						break
					}
					if try == 5 {
						t.Errorf("device %d: no reply to message %d", d, mid)
						return
					}
				}
			}
		})
	}
	wg.Wait()
	if n := l.Peers(); n != 50 {
		t.Errorf("%d peers, want 50", n)
	}
	l.Stop()
	if err := l.Wait(); err != nil {
		t.Error(err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.served) != 1000 || strings.Join(r.refused, "") != "" {
		t.Errorf("served %d requests, want each of 1000 once; refused %q", len(r.served), r.refused)
	}
}
