package coap

import (
	"bytes"
	"math/rand/v2"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/plgd-dev/go-coap/v3/message"
	"github.com/plgd-dev/go-coap/v3/message/codes"
	"github.com/plgd-dev/go-coap/v3/udp/coder"
)

// Fault injection between a device and the server (#976, design §4.3). The
// tests reach the transport through Binding.ListenUDP only, so they run
// unchanged on every implementation behind it.

// faults are the chances, per datagram and direction, that it is lost, sent
// twice, or held back for up to maxDelay so that later ones overtake it.
type faults struct {
	loss, dup, reorder float64
	maxDelay           time.Duration
}

// injector draws the faults. Each direction has its own sequence, so that a
// seed gives nearly the same run again however the two interleave.
type injector struct {
	faults
	mu  sync.Mutex
	rng [2]*rand.Rand // from the server, from the client
}

// inject makes p apply f from now on. The seed is printed if the test fails;
// put it here instead of rand.Uint64() to repeat a run.
func (p *udpProxy) inject(f faults) {
	seed := rand.Uint64()
	p.t.Cleanup(func() {
		if p.t.Failed() {
			p.t.Logf("fault injection seed %d", seed)
		}
	})
	in := &injector{faults: f, rng: [2]*rand.Rand{rand.New(rand.NewPCG(seed, 0)), rand.New(rand.NewPCG(seed, 1))}}
	p.mu.Lock()
	p.faults = in
	p.mu.Unlock()
}

// copies returns the delay of each copy of a datagram to send.
func (in *injector) copies(up bool) []time.Duration {
	in.mu.Lock()
	defer in.mu.Unlock()
	r := in.rng[0]
	if up {
		r = in.rng[1]
	}
	// Always five draws, so that one outcome does not shift the next ones.
	lost, twice := r.Float64() < in.loss, r.Float64() < in.dup
	var out []time.Duration
	for range 2 {
		late, d := r.Float64() < in.reorder, time.Duration(r.Float64()*float64(in.maxDelay))
		if !late {
			d = 0
		}
		out = append(out, d)
	}
	switch {
	case lost:
		return nil
	case twice:
		return out
	}
	return out[:1]
}

// forward sends d on with write, after tamper and the injected faults.
func (p *udpProxy) forward(d datagram, write func([]byte)) {
	out := p.pass(d)
	if out == nil {
		return
	}
	p.mu.Lock()
	in := p.faults
	p.mu.Unlock()
	if in == nil {
		write(out)
		return
	}
	for _, delay := range in.copies(d.up) {
		if delay == 0 {
			write(out)
			continue
		}
		b := bytes.Clone(out)
		time.AfterFunc(delay, func() { write(b) })
	}
}

// through connects a device to the UDP listener through a proxy of its own.
func (h *harness) through(t *testing.T, ep string) (*udpProxy, *rawPeer) {
	t.Helper()
	px := newProxy(t, h.addr)
	h.addr = px.Addr()
	d := h.rawPeer(t, ep, false)
	px.mu.Lock()
	px.device = d.conn.LocalAddr().(*net.UDPAddr).AddrPort()
	px.mu.Unlock()
	return px, d
}

// hold stops handlers of the server until open is called. Defer open: a failed
// test must not leave the server waiting.
type hold struct {
	entered chan struct{}
	release chan struct{}
	open    func()
}

func newHold() *hold {
	h := &hold{entered: make(chan struct{}, 4096), release: make(chan struct{})}
	h.open = sync.OnceFunc(func() { close(h.release) })
	return h
}

func (h *hold) wait() {
	h.entered <- struct{}{}
	<-h.release
}

// waiting returns once n calls have arrived.
func (h *hold) waiting(t *testing.T, n int) {
	t.Helper()
	for i := range n {
		select {
		case <-h.entered:
		case <-time.After(5 * time.Second):
			t.Fatalf("%d calls arrived, want %d", i, n)
		}
	}
}

func decode(t *testing.T, b []byte) message.Message {
	t.Helper()
	m := message.Message{Options: make(message.Options, 0, 32)}
	if _, err := coder.DefaultCoder.Decode(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// Datagrams from elsewhere reach neither the device nor the server, and do not
// make the proxy answer to another address.
func TestProxyIgnoresStrangers(t *testing.T) {
	h := newHarness(t)
	px, d := h.through(t, "raw")
	d.register("raw")
	stranger, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer stranger.Close()
	before := px.mark()
	for _, to := range []string{px.Addr(), px.UpstreamAddr()} {
		a, err := net.ResolveUDPAddr("udp", to)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := stranger.WriteToUDP([]byte{recHandshake, 0xfe, 0xfd}, a); err != nil {
			t.Fatal(err)
		}
	}
	if m, ok := d.recv(100 * time.Millisecond); ok {
		t.Errorf("the device got %v", m)
	}
	if n := px.mark() - before; n != 0 {
		t.Errorf("%d datagrams of a stranger forwarded", n)
	}
	done := h.readAsync("raw")
	req := d.mustRecv("Read request")
	d.send(message.Message{Type: message.Acknowledgement, Code: codes.Content, MessageID: req.MessageID, Token: req.Token, Payload: []byte("x")})
	if err := <-done; err != nil {
		t.Error(err)
	}
}

func TestInjector(t *testing.T) {
	const n = 10000
	in := &injector{faults: faults{loss: 0.2, dup: 0.2, reorder: 0.5, maxDelay: time.Second},
		rng: [2]*rand.Rand{rand.New(rand.NewPCG(1, 0)), rand.New(rand.NewPCG(1, 1))}}
	var lost, twice, sent, late int
	for range n {
		c := in.copies(true)
		switch len(c) {
		case 0:
			lost++
		case 2:
			twice++
		}
		for _, d := range c {
			sent++
			if d > 0 {
				late++
			}
		}
	}
	for _, tc := range []struct {
		name      string
		got, want float64
	}{
		{"lost", float64(lost) / n, 0.2},
		{"sent twice", float64(twice) / n, 0.8 * 0.2},
		{"late", float64(late) / float64(sent), 0.5},
	} {
		if tc.got < tc.want-0.02 || tc.got > tc.want+0.02 {
			t.Errorf("%s: %.3f, want %.2f", tc.name, tc.got, tc.want)
		}
	}
}
