package coap

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"net"
	"net/netip"
	"sync"
	"time"

	"github.com/plgd-dev/go-coap/v3/message"
	coapnet "github.com/plgd-dev/go-coap/v3/net"
	"github.com/plgd-dev/go-coap/v3/udp/client"
)

// udpListener serves plain UDP through go-coap's DTLS server, which takes any
// net.Conn. go-coap's UDP server (v3.10.0) drops a notification from an
// address it has no connection for before any hook of ours, so a device lost
// its notifications when its NAT mapping changed (#995).
//
// An unknown address gets a connection with a request, or with a notification
// whose token belongs to an active observation that does not use DTLS (known;
// processUDP checks the rest of its security). RFC 7252 §5.3.2 wants
// a response to come from the address of the request; the token, 8 random
// bytes, replaces that check here. On NoSec, who can read the traffic can thus
// forge a notification, as they can by forging the source address; OSCORE
// still verifies it. A notification does not move the registration to the new
// address. Datagrams sent to a multicast group are ignored.
type udpListener struct {
	sock   *coapnet.UDPConn
	known  func(token []byte) bool
	room   func() bool // makes room for a new address, or refuses it
	accept chan *udpConn
	done   chan struct{}
	once   sync.Once

	mu    sync.Mutex
	conns map[udpKey]*udpConn
}

// udpKey tells connections apart: a device that reaches the server on two of
// its addresses gets the answers from the one it used.
type udpKey struct {
	remote  netip.AddrPort
	local   netip.Addr
	ifIndex int // link-local only
}

// udpHeld is how many datagrams wait for a connection to be set up, like
// go-coap's receive queue.
const udpHeld = 16

func newUDPListener(addr string, known func([]byte) bool, room func() bool) (*udpListener, error) {
	sock, err := coapnet.NewListenUDP("udp", addr)
	if err != nil {
		return nil, err
	}
	l := &udpListener{sock: sock, known: known, room: room, accept: make(chan *udpConn, 128), done: make(chan struct{}), conns: map[udpKey]*udpConn{}}
	go l.readLoop()
	return l, nil
}

func (l *udpListener) AcceptWithContext(ctx context.Context) (net.Conn, error) {
	select {
	case c := <-l.accept:
		return c, nil
	case <-l.done:
		return nil, coapnet.ErrListenerIsClosed
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (l *udpListener) Close() error {
	l.once.Do(func() { close(l.done) })
	return l.sock.Close()
}

func (l *udpListener) readLoop() {
	buf := make([]byte, 1<<16)
	for {
		var from *net.UDPAddr
		var cm *coapnet.ControlMessage
		n, err := l.sock.ReadWithOptions(buf, coapnet.WithGetRemoteAddr(&from), coapnet.WithGetControlMessage(&cm))
		if err != nil {
			if coapnet.IsCancelOrCloseError(err) {
				_ = l.Close()
				return
			}
			continue
		}
		if !cm.IsGroup() {
			l.route(from, &coapnet.ControlMessage{Src: cm.ReplySource(), IfIndex: cm.ReplyIfIndex(from.IP)}, buf[:n])
		}
	}
}

// route hands datagram b to the connection of its sender. reply holds the
// source address and interface of the answers.
func (l *udpListener) route(from *net.UDPAddr, reply *coapnet.ControlMessage, b []byte) {
	local, _ := netip.AddrFromSlice(reply.Src)
	k := udpKey{from.AddrPort(), local, reply.IfIndex}
	l.mu.Lock()
	c := l.conns[k]
	l.mu.Unlock()
	if c == nil {
		create, reset := l.admit(b)
		if reset {
			_ = l.reset(from, reply, binary.BigEndian.Uint16(b[2:]))
		}
		if !create || !l.room() {
			return // a refused CON is sent again
		}
		c = &udpConn{l: l, key: k, remote: from, reply: reply, closed: make(chan struct{})}
		l.mu.Lock()
		l.conns[k] = c
		l.mu.Unlock()
		select {
		case l.accept <- c:
		case <-l.done:
			return
		}
	}
	c.deliver(b)
}

// admit reports whether datagram b from an unknown address may create a
// connection, and whether it is rejected with a Reset: a CON (RFC 7252 §4.2),
// and a notification of either type, to end its observation (OBS-02).
func (l *udpListener) admit(b []byte) (create, reset bool) {
	if len(b) < 4 || b[0]>>6 != 1 {
		return false, false
	}
	typ, code, tkl := message.Type(b[0]>>4&3), b[1], int(b[0]&0xf)
	con := typ == message.Confirmable
	if !con && typ != message.NonConfirmable {
		return false, false
	}
	if tkl > message.MaxTokenSize || len(b) < 4+tkl {
		return false, con
	}
	switch {
	case code > 0 && code < 32: // request
		return true, false
	case code >= 64 && code < 192: // response
		known := l.known(b[4 : 4+tkl])
		return known, !known
	}
	return false, con
}

func (l *udpListener) reset(to *net.UDPAddr, reply *coapnet.ControlMessage, mid uint16) error {
	return l.write(to, reply, binary.BigEndian.AppendUint16([]byte{0x70, 0}, mid))
}

func (l *udpListener) write(to *net.UDPAddr, reply *coapnet.ControlMessage, b []byte) error {
	return l.sock.WriteWithOptions(b, coapnet.WithRemoteAddr(to), coapnet.WithControlMessage(reply))
}

// udpConn is the connection of one device. Datagrams do not pass through
// Read, whose buffer go-coap allocates per connection: the read loop hands
// them to go-coap as its UDP server does.
type udpConn struct {
	l      *udpListener
	key    udpKey
	remote *net.UDPAddr
	reply  *coapnet.ControlMessage
	closed chan struct{}
	once   sync.Once

	mu   sync.Mutex
	cc   *client.Conn // set by attachUDP
	held [][]byte     // received before that
}

// attachUDP starts processing the datagrams of cc.
func attachUDP(cc *client.Conn) {
	c, ok := cc.NetConn().(*udpConn)
	if !ok {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cc = cc
	for _, b := range c.held {
		c.process(b)
	}
	c.held = nil
}

func (c *udpConn) deliver(b []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cc != nil {
		c.process(b)
	} else if len(c.held) < udpHeld {
		c.held = append(c.held, bytes.Clone(b))
	}
}

func (c *udpConn) process(b []byte) {
	err := c.cc.ProcessNonBlocking(nil, b)
	var bad *client.MalformedMessageError
	switch {
	case err == nil, errors.Is(err, client.ErrReceivedMessageQueueFull): // as if lost: a CON is sent again
	case errors.As(err, &bad):
		if bad.HasHeader && !bad.InvalidVersion && bad.Type == message.Confirmable {
			_ = c.l.reset(c.remote, c.reply, uint16(bad.MessageID))
		}
	default:
		_ = c.cc.Close()
	}
}

// Read waits for the end of the connection.
func (c *udpConn) Read([]byte) (int, error) {
	select {
	case <-c.closed:
	case <-c.l.done:
	}
	return 0, net.ErrClosed
}

func (c *udpConn) Write(b []byte) (int, error) {
	select {
	case <-c.closed:
		return 0, net.ErrClosed
	default:
	}
	if err := c.l.write(c.remote, c.reply, b); err != nil {
		return 0, err
	}
	return len(b), nil
}

func (c *udpConn) Close() error {
	c.once.Do(func() {
		close(c.closed)
		c.l.mu.Lock()
		if c.l.conns[c.key] == c {
			delete(c.l.conns, c.key)
		}
		c.l.mu.Unlock()
	})
	return nil
}

func (c *udpConn) LocalAddr() net.Addr  { return c.l.sock.LocalAddr() }
func (c *udpConn) RemoteAddr() net.Addr { return c.remote }

// Deadlines do nothing: Read ends with Close, and sending a datagram does not
// wait for the device.
func (c *udpConn) SetDeadline(time.Time) error      { return nil }
func (c *udpConn) SetReadDeadline(time.Time) error  { return nil }
func (c *udpConn) SetWriteDeadline(time.Time) error { return nil }
