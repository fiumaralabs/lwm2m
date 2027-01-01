// Package dropproxy is a TCP proxy for tests that can lose connections silently,
// as a failover or a firewall that forgets its state does: nothing arrives any
// more, and neither side sees an error.
package dropproxy

import (
	"net"
	"sync"
	"sync/atomic"
	"testing"
)

type Proxy struct {
	net.Listener
	target  string
	dropNew atomic.Bool

	mu    sync.Mutex
	links []*link
	done  bool
}

type link struct {
	in, out net.Conn
	dropped atomic.Bool
}

// New starts a proxy to target on a local port. It stops when t ends.
func New(t testing.TB, target string) *Proxy {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &Proxy{Listener: ln, target: target}
	t.Cleanup(p.stop)
	go p.serve()
	return p
}

func (p *Proxy) serve() {
	for {
		in, err := p.Accept()
		if err != nil {
			return
		}
		out, err := net.Dial("tcp", p.target)
		if err != nil {
			in.Close()
			continue
		}
		l := &link{in: in, out: out}
		l.dropped.Store(p.dropNew.Load())
		p.mu.Lock()
		p.links = append(p.links, l)
		done := p.done
		p.mu.Unlock()
		if done {
			in.Close()
			out.Close()
			return
		}
		go l.copy(out, in)
		go l.copy(in, out)
	}
}

// copy keeps reading after a drop, so that the sender sees no error.
func (l *link) copy(dst, src net.Conn) {
	buf := make([]byte, 32<<10)
	for {
		n, err := src.Read(buf)
		if !l.dropped.Load() {
			if _, werr := dst.Write(buf[:n]); werr != nil || err != nil {
				l.in.Close()
				l.out.Close()
				return
			}
		}
		if err != nil {
			return
		}
	}
}

// Drop loses the open connections for good. New ones are lost too until Restore
// if all is set, and work otherwise.
func (p *Proxy) Drop(all bool) {
	p.dropNew.Store(all)
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, l := range p.links {
		l.dropped.Store(true)
	}
}

// Restore lets new connections work again.
func (p *Proxy) Restore() { p.dropNew.Store(false) }

func (p *Proxy) stop() {
	p.Close()
	p.mu.Lock()
	defer p.mu.Unlock()
	p.done = true
	for _, l := range p.links {
		l.in.Close()
		l.out.Close()
	}
}
