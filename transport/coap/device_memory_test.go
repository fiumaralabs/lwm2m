package coap

import (
	"fmt"
	"net"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/server"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

func entries(m *sync.Map) (n int) {
	m.Range(func(_, _ any) bool { n++; return true })
	return n
}

// eventually waits up to 5 s for ok.
func eventually(ok func() bool) bool {
	for range 500 {
		if ok() {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return ok()
}

func closeConns(b *Binding) {
	b.peers.Range(func(_, v any) bool { _ = v.(*coapPeer).cc.Close(); return true })
}

// A registered device costs the two goroutines go-coap runs for its
// connection and none of ours (#1003), and its peer is forgotten when the
// connection ends.
func TestGoroutinesPerDevice(t *testing.T) {
	const n = 100
	h := onTransport(t, UDPGoCoAP)
	before := runtime.NumGoroutine()
	for i := range n {
		ep := fmt.Sprintf("dev-%d", i)
		h.rawPeer(t, ep, false).register(ep)
	}
	limit := before + 2*n + n/10 // some slack for goroutines about to end
	if !eventually(func() bool { return runtime.NumGoroutine() <= limit }) {
		t.Errorf("%.2f goroutines per device, want 2", float64(runtime.NumGoroutine()-before)/n)
	}
	if got := entries(&h.b.peers); got != n {
		t.Fatalf("%d peers, want %d", got, n)
	}
	closeConns(h.b)
	if !eventually(func() bool { return entries(&h.b.peers) == 0 }) {
		t.Errorf("%d peers left after their connections closed", entries(&h.b.peers))
	}
}

// The OSCORE peer of a connection has no goroutine and is forgotten with the
// connection, also when it is made after the connection closed.
func TestOSCOREPeerForgottenOnClose(t *testing.T) {
	h := onTransport(t, UDPGoCoAP)
	h.rawPeer(t, "dev", false).register("dev") // without OSCORE, so before Put
	o := h.b.EnableOSCORE()
	if err := o.Put("dev", clientParams("dev").Reverse()); err != nil {
		t.Fatal(err)
	}
	e, _ := o.Get("dev")
	var p *coapPeer
	h.b.peers.Range(func(_, v any) bool { p = v.(*coapPeer); return false })

	before := runtime.NumGoroutine()
	o.peer(p.cc, e)
	if got := runtime.NumGoroutine(); got > before {
		t.Errorf("%d more goroutines for an OSCORE peer, want 0", got-before)
	}
	if got := entries(&o.peers); got != 1 {
		t.Fatalf("%d OSCORE peers, want 1", got)
	}
	gone := func() bool { return entries(&o.peers) == 0 && entries(&h.b.peers) == 0 }
	closeConns(h.b)
	if !eventually(gone) {
		t.Fatal("peers left after the connection closed")
	}
	o.peer(p.cc, e)
	if !eventually(gone) {
		t.Error("peers left that were made after the connection closed")
	}
}

// BenchmarkMemoryPerDevice reports what a registered, idle device on plain
// UDP keeps after a garbage collection. The device's own socket is included.
func BenchmarkMemoryPerDevice(b *testing.B) {
	const n = 2000
	inUse := func() (bytes, goroutines float64) {
		runtime.GC()
		runtime.GC()
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		return float64(m.HeapAlloc + m.StackInuse), float64(runtime.NumGoroutine())
	}
	for b.Loop() {
		srv := server.New(server.Config{})
		cb := New(srv)
		addr, err := cb.ListenUDP("127.0.0.1:0")
		if err != nil {
			b.Fatal(err)
		}
		bytes0, goroutines0 := inUse()
		conns := make([]net.Conn, n)
		buf := make([]byte, 2048)
		for i := range conns {
			c, err := net.Dial("udp", addr.String())
			if err != nil {
				b.Fatal(err)
			}
			conns[i] = c
			d := &rawPeer{conn: c}
			if err := d.write(d.request(codes.POST, "rd", []byte("</3/0>"), registerQuery(fmt.Sprintf("dev-%d", i))...)); err != nil {
				b.Fatal(err)
			}
			_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
			if _, err := c.Read(buf); err != nil || codes.Code(buf[1]) != codes.Created {
				b.Fatalf("register: %v %v", codes.Code(buf[1]), err)
			}
		}
		bytes1, goroutines1 := inUse()
		b.ReportMetric((bytes1-bytes0)/n, "B/device")
		b.ReportMetric((goroutines1-goroutines0)/n, "goroutines/device")
		for _, c := range conns {
			_ = c.Close()
		}
		_ = cb.Close()
		_ = srv.Close()
	}
}
