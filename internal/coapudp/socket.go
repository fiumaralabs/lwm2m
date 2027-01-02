package coapudp

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"sync/atomic"
	"time"

	"golang.org/x/net/ipv4"
	"golang.org/x/net/ipv6"
)

// socket is one UDP socket, read by one goroutine and written by any.
type socket struct {
	conn  *net.UDPConn
	v6    bool // IPv4 devices then have IPv4-mapped addresses
	any   bool // bound to all addresses: the kernel tells which one was used
	group *broadcasts

	// of the reader
	oob []byte
	cm4 ipv4.ControlMessage
	cm6 ipv6.ControlMessage
}

// route is where a datagram came from, and how to answer it: a device takes an
// answer only from the address it sent to.
type route struct {
	remote  netip.AddrPort
	local   netip.Addr // only if the socket is bound to all addresses
	ifIndex int        // only if the exchange is link-local
}

// listen opens n sockets on addr, all with the same port.
func listen(addr string, n int) ([]*socket, error) {
	// A plain bind fails if the port is in use. SO_REUSEPORT would share it with
	// another daemon of the same user, and each would get part of the traffic.
	// Two daemons that start at the same moment can still both pass.
	for attempt := 0; ; attempt++ {
		first, err := net.ListenPacket("udp", addr)
		if err != nil {
			return nil, err
		}
		if n == 1 {
			s, err := newSocket(first.(*net.UDPConn))
			if err != nil {
				return nil, err
			}
			return []*socket{s}, nil
		}
		bound := first.LocalAddr().(*net.UDPAddr)
		want, err := net.ResolveUDPAddr("udp", addr)
		if err == nil {
			err = first.Close()
		}
		if err != nil {
			return nil, err
		}
		chosen := want.Port == 0
		want.Port = bound.Port
		l, err := listenShared(want.String(), n)
		if err != nil && chosen && attempt < 10 {
			continue // someone else got the port meanwhile
		}
		return l, err
	}
}

func listenShared(addr string, n int) ([]*socket, error) {
	lc := net.ListenConfig{Control: sharePort}
	var l []*socket
	for range n {
		c, err := lc.ListenPacket(context.Background(), "udp", addr)
		var s *socket
		if err == nil {
			s, err = newSocket(c.(*net.UDPConn))
		}
		if err != nil {
			for _, s := range l {
				_ = s.conn.Close()
			}
			return nil, err
		}
		l = append(l, s)
	}
	return l, nil
}

// newSocket takes over c, and closes it on an error.
func newSocket(c *net.UDPConn) (*socket, error) {
	ip := c.LocalAddr().(*net.UDPAddr).AddrPort().Addr()
	s := &socket{conn: c, v6: ip.Is6() && !ip.Is4In6(), any: ip.IsUnspecified(), group: localBroadcasts}
	if !s.any {
		return s, nil
	}
	s.oob = make([]byte, 128)
	var err error
	if s.v6 {
		err = ipv6.NewPacketConn(c).SetControlMessage(ipv6.FlagDst|ipv6.FlagInterface, true)
	} else {
		err = ipv4.NewPacketConn(c).SetControlMessage(ipv4.FlagDst|ipv4.FlagInterface, true)
	}
	if err != nil {
		_ = c.Close()
		return nil, err
	}
	return s, nil
}

// read waits for a datagram. ok is false for one to ignore: it was sent to a
// group, which CoAP answers only for requests we do not support (RFC 7252 §8).
func (s *socket) read(b []byte) (n int, r route, ok bool, err error) {
	n, oobn, _, from, err := s.conn.ReadMsgUDPAddrPort(b, s.oob)
	if err != nil {
		return 0, route{}, false, err
	}
	r.remote = netip.AddrPortFrom(from.Addr().Unmap(), from.Port())
	if !s.any {
		return n, r, true, nil
	}
	dst, ifIndex := s.destination(s.oob[:oobn])
	if !dst.IsValid() { // the kernel did not say: let it choose
		return n, r, true, nil
	}
	if dst.IsMulticast() || s.group.has(dst) {
		return n, r, false, nil
	}
	r.local = dst
	if dst.IsLinkLocalUnicast() || r.remote.Addr().IsLinkLocalUnicast() {
		r.ifIndex = ifIndex
	}
	return n, r, true, nil
}

func (s *socket) destination(oob []byte) (netip.Addr, int) {
	var ip net.IP
	var ifIndex int
	if s.v6 {
		s.cm6.Dst = s.cm6.Dst[:0]
		if s.cm6.Parse(oob) != nil {
			return netip.Addr{}, 0
		}
		ip, ifIndex = s.cm6.Dst, s.cm6.IfIndex
	} else {
		s.cm4.Dst = s.cm4.Dst[:0]
		if s.cm4.Parse(oob) != nil {
			return netip.Addr{}, 0
		}
		ip, ifIndex = s.cm4.Dst, s.cm4.IfIndex
	}
	a, _ := netip.AddrFromSlice(ip)
	return a.Unmap(), ifIndex
}

// source is the control message that makes an answer leave from r.local.
func (r route) source() []byte {
	switch {
	case !r.local.IsValid():
		return nil
	case r.local.Is4():
		return (&ipv4.ControlMessage{Src: r.local.AsSlice(), IfIndex: r.ifIndex}).Marshal()
	}
	return (&ipv6.ControlMessage{Src: r.local.AsSlice(), IfIndex: r.ifIndex}).Marshal()
}

// write sends b along r. oob is r.source(), which a peer keeps.
func (s *socket) write(b []byte, r route, oob []byte) error {
	to := r.remote
	if s.v6 && to.Addr().Is4() {
		to = netip.AddrPortFrom(netip.AddrFrom16(to.Addr().As16()), to.Port())
	}
	_, _, err := s.conn.WriteMsgUDPAddrPort(b, oob, to)
	return err
}

// broadcasts knows the broadcast addresses of the local IPv4 networks. The
// kernel delivers what is sent there like any other datagram (#1012).
type broadcasts struct {
	interfaces func() ([]net.Addr, error)
	current    atomic.Pointer[broadcastSet]
	reading    atomic.Bool
}

type broadcastSet struct {
	addrs map[netip.Addr]bool
	at    time.Time
}

var localBroadcasts = &broadcasts{interfaces: net.InterfaceAddrs}

const broadcastsAge = time.Second

// has never waits for another reader, except the first time.
func (b *broadcasts) has(a netip.Addr) bool {
	if !a.Is4() {
		return false
	}
	if a == netip.AddrFrom4([4]byte{255, 255, 255, 255}) {
		return true
	}
	set := b.current.Load()
	if set == nil || time.Since(set.at) >= broadcastsAge && b.reading.CompareAndSwap(false, true) {
		next := &broadcastSet{at: time.Now()}
		if l, err := b.interfaces(); err == nil {
			next.addrs = broadcastAddrs(l)
		} else if set != nil {
			next.addrs = set.addrs
		}
		b.current.Store(next)
		if set != nil {
			b.reading.Store(false)
		}
		set = next
	}
	return set.addrs[a]
}

func broadcastAddrs(l []net.Addr) map[netip.Addr]bool {
	set := map[netip.Addr]bool{}
	for _, a := range l {
		n, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		ip := n.IP.To4()
		ones, bits := n.Mask.Size()
		if ip == nil || bits != 32 || ones > 30 { // /31 and /32 have none (RFC 3021)
			continue
		}
		var bc [4]byte
		for i := range bc {
			bc[i] = ip[i] | ^n.Mask[i]
		}
		set[netip.AddrFrom4(bc)] = true
	}
	return set
}

// socketClosed reports whether a read failed because the socket was closed. Other
// errors belong to one datagram, such as an ICMP message, and reading goes on.
func socketClosed(err error) bool { return errors.Is(err, net.ErrClosed) }
