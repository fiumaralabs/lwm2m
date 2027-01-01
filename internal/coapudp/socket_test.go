package coapudp

import (
	"errors"
	"net"
	"net/netip"
	"runtime"
	"testing"
	"time"
)

func openSockets(t *testing.T, addr string, n int) ([]*socket, uint16) {
	t.Helper()
	l, err := listen(addr, n)
	if err != nil {
		t.Skipf("listen on %s: %v", addr, err)
	}
	t.Cleanup(func() {
		for _, s := range l {
			_ = s.conn.Close()
		}
	})
	return l, l[0].conn.LocalAddr().(*net.UDPAddr).AddrPort().Port()
}

func dial(t *testing.T, ip string, port uint16) *net.UDPConn {
	t.Helper()
	c, err := net.DialUDP("udp", nil, net.UDPAddrFromAddrPort(netip.AddrPortFrom(netip.MustParseAddr(ip), port)))
	if err != nil {
		t.Skip(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// A device with a connected socket gets the answer, whichever address of the
// server it used.
func TestSocketAnswersFromAddressUsed(t *testing.T) {
	for _, tc := range []struct{ listen, dst string }{
		{"127.0.0.1:0", "127.0.0.1"},
		{"[::1]:0", "::1"},
		{"0.0.0.0:0", "127.0.0.1"},
		{"0.0.0.0:0", "127.0.0.2"},
		{":0", "127.0.0.1"},
		{":0", "127.0.0.2"},
		{":0", "::1"},
	} {
		t.Run(tc.listen+" "+tc.dst, func(t *testing.T) {
			if tc.dst == "127.0.0.2" && runtime.GOOS != "linux" {
				t.Skip("only Linux has all of 127.0.0.0/8 on the loopback interface")
			}
			l, port := openSockets(t, tc.listen, 1)
			c := dial(t, tc.dst, port)
			if _, err := c.Write([]byte("question")); err != nil {
				t.Fatal(err)
			}
			b := make([]byte, 100)
			_ = l[0].conn.SetReadDeadline(time.Now().Add(3 * time.Second))
			n, r, ok, err := l[0].read(b)
			if err != nil || !ok || string(b[:n]) != "question" {
				t.Fatalf("read %q, %v, %v", b[:n], ok, err)
			}
			if want := c.LocalAddr().(*net.UDPAddr).AddrPort(); r.remote != netip.AddrPortFrom(want.Addr().Unmap(), want.Port()) {
				t.Errorf("from %v, want %v", r.remote, want)
			}
			if l[0].any != r.local.IsValid() || l[0].any && r.local.String() != tc.dst {
				t.Errorf("sent to %v, want %s", r.local, tc.dst)
			}
			if err := l[0].write([]byte("answer"), r, r.source()); err != nil {
				t.Fatal(err)
			}
			_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
			if n, err = c.Read(b); err != nil || string(b[:n]) != "answer" {
				t.Errorf("got %q, %v", b[:n], err)
			}
		})
	}
}

// A port in use is refused, although our own sockets share theirs.
func TestSocketPortInUse(t *testing.T) {
	_, port := openSockets(t, "127.0.0.1:0", defaultReaders())
	l, err := listen(netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), port).String(), defaultReaders())
	if err == nil {
		for _, s := range l {
			_ = s.conn.Close()
		}
		t.Fatal("a second listener on the same port was accepted")
	}
}

// Every one of several sockets has the same port, and a device stays on one.
func TestSocketsShareTraffic(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("one socket elsewhere")
	}
	const n, devices = 4, 200
	l, port := openSockets(t, "127.0.0.1:0", n)
	if len(l) != n {
		t.Fatalf("%d sockets, want %d", len(l), n)
	}
	for range devices {
		c := dial(t, "127.0.0.1", port)
		for range 2 {
			if _, err := c.Write([]byte("x")); err != nil {
				t.Fatal(err)
			}
		}
	}
	at := map[netip.AddrPort]int{}
	used := 0
	for i, s := range l {
		got := 0
		for b := make([]byte, 10); ; got++ {
			_ = s.conn.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
			_, r, _, err := s.read(b)
			if err != nil {
				break
			}
			if before, seen := at[r.remote]; seen && before != i {
				t.Errorf("%v reached sockets %d and %d", r.remote, before, i)
			}
			at[r.remote] = i
		}
		if got > 0 {
			used++
		}
	}
	if len(at) != devices || used != n {
		t.Errorf("%d devices on %d sockets, want %d on %d", len(at), used, devices, n)
	}
}

func TestBroadcastAddresses(t *testing.T) {
	network := func(s string) net.Addr {
		ip, n, err := net.ParseCIDR(s)
		if err != nil {
			t.Fatal(err)
		}
		n.IP = ip
		return n
	}
	l := []net.Addr{network("172.17.0.1/16"), network("10.1.2.3/30"), network("192.0.2.1/31"), network("192.0.2.9/32"), network("fe80::1/64")}
	var fail error
	b := &broadcasts{interfaces: func() ([]net.Addr, error) { return l, fail }}
	check := func(a string, want bool) {
		t.Helper()
		if got := b.has(netip.MustParseAddr(a)); got != want {
			t.Errorf("%s: %v, want %v", a, got, want)
		}
	}
	expire := func() { b.current.Load().at = time.Now().Add(-broadcastsAge) }
	check("172.17.255.255", true)
	check("10.1.2.3", true)
	check("10.1.2.2", false)
	check("172.17.0.1", false)
	check("192.0.2.1", false)
	check("192.0.2.9", false)
	check("255.255.255.255", true)
	check("fe80::1", false)
	expire()
	fail = errors.New("no interfaces")
	check("172.17.255.255", true) // keeps what it knew
	l, fail = nil, nil
	expire()
	check("172.17.255.255", false)
}
