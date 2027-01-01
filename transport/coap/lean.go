package coap

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/internal/coapudp"
	"github.com/fiumaralabs/lwm2m/security/oscore"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/plgd-dev/go-coap/v3/message"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

// UDPTransport selects what serves plain UDP. DTLS always uses go-coap.
type UDPTransport string

const (
	// UDPGoCoAP uses go-coap.
	UDPGoCoAP UDPTransport = "gocoap"
	// UDPLean keeps no goroutine or socket per device
	// (doc/design/udp-transport.md). It is not finished: requests to devices,
	// notifications, block-wise transfers and OSCORE do not work on it yet.
	// What it does not support is refused, and has no effect.
	UDPLean UDPTransport = "lean"
)

// WithUDPTransport selects the transport of ListenUDP. The default is
// DefaultUDPTransport.
func WithUDPTransport(t UDPTransport) Option {
	return func(b *Binding) { b.udpTransport = t }
}

// WithInboundDuplicateCallback is told of each repeated confirmable message on
// the lean UDP transport, which does not use WithInboundCONCallback. The
// callback may run concurrently and must not block.
func WithInboundDuplicateCallback(fn func()) Option {
	return func(b *Binding) { b.onDuplicate = fn }
}

// WithUDPRefusedCallback is told why the lean UDP transport did not answer a
// message: for lack of room, or because it does not support it. There are few
// reasons, all fixed. The callback may run concurrently and must not block.
func WithUDPRefusedCallback(fn func(reason string)) Option {
	return func(b *Binding) { b.onRefused = fn }
}

func (b *Binding) listenLean(addr string) (net.Addr, error) {
	cfg := coapudp.Config{
		MaxUnregistered: b.maxPeers,
		Registers:       b.srv.Config().MaxConcurrentAdmissions,
		Idle:            b.held.limit(),
		NewPeer: func(p *coapudp.Peer) any {
			a := p.RemoteAddr()
			return &leanPeer{p: p, addr: a, id: server.Identity{Mode: server.ModeNoSec, Addr: a.String()}}
		},
		Registered: func(p *coapudp.Peer) bool { return b.srv.Registered(p.Value.(*leanPeer)) },
		Observed:   b.observedOverUDP,
		Classify:   classify,
		Serve:      b.serveLean,
		Duplicate:  b.onDuplicate,
		Refused:    b.onRefused,
	}
	if cfg.Duplicate == nil {
		cfg.Duplicate = func() {}
	}
	if cfg.Refused == nil {
		cfg.Refused = func(string) {}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return nil, net.ErrClosed
	}
	l, err := coapudp.Listen(addr, cfg)
	if err != nil {
		return nil, err
	}
	b.lean = append(b.lean, l)
	return l.Addr(), nil
}

// leanPeer is the Peer of one address on the lean UDP transport.
type leanPeer struct {
	p    *coapudp.Peer
	addr net.Addr
	id   server.Identity
}

var errLeanExchange = errors.New("coap: the lean UDP transport cannot send requests to devices yet")

func (p *leanPeer) Exchange(context.Context, *server.Message) (*server.Message, error) {
	return nil, errLeanExchange
}
func (p *leanPeer) Identity() server.Identity { return p.id }
func (p *leanPeer) RemoteAddr() net.Addr      { return p.addr }
func (p *leanPeer) Binding() string           { return "U" }

// RegistrationChanged implements server.RegistrationPeer.
func (p *leanPeer) RegistrationChanged() { p.p.RegistrationChanged() }

// classify tells the transport what the core will lock for request m: the
// endpoint name of a Register, and the location of an Update or De-register. It
// reads the path as Server.HandleUplink does, which ignores slashes around it.
func classify(m *message.Message) (register bool, name string) {
	first, last, err := m.Options.Find(message.URIPath)
	if err != nil {
		return false, ""
	}
	path := m.Options[first:last]
	for len(path) > 0 && len(path[0].Value) == 0 {
		path = path[1:]
	}
	for len(path) > 0 && len(path[len(path)-1].Value) == 0 {
		path = path[:len(path)-1]
	}
	if len(path) == 0 || string(path[0].Value) != "rd" {
		return false, ""
	}
	switch {
	case len(path) == 1 && m.Code == codes.POST:
		first, last, err := m.Options.Find(message.URIQuery)
		if err != nil {
			return true, ""
		}
		for _, q := range m.Options[first:last] {
			if v, ok := bytes.CutPrefix(q.Value, []byte("ep=")); ok {
				return true, string(v) // a second one makes it a bad request
			}
		}
		return true, ""
	case len(path) == 2 && (m.Code == codes.POST || m.Code == codes.DELETE):
		return false, string(path[1].Value)
	}
	return false, ""
}

// serveLean handles a request on a worker of the lean UDP transport.
func (b *Binding) serveLean(p *coapudp.Peer, m *message.Message, arrived time.Time) (message.Message, func()) {
	if o := b.oscore.Load(); o != nil {
		if refusal := o.guard(false, m.Token, m.Options); refusal != 0 {
			return oscore.PlainError(refusal, ""), func() {}
		}
	}
	req := requestFrom(m)
	req.Received = arrived
	resp, after := b.srv.HandleUplink(p.Value.(*leanPeer), req)
	return toCoAPMessage(resp), after
}

// requestFrom is FromPool for a request in a buffer that is used again: the
// result does not refer to m.
func requestFrom(m *message.Message) *server.Message {
	mid := uint16(m.MessageID)
	out := &server.Message{Code: m.Code, Path: "/", Token: bytes.Clone(m.Token), MessageID: &mid}
	if p, err := m.Options.Path(); err == nil {
		out.Path = "/" + strings.TrimPrefix(p, "/")
	}
	out.Query, _ = m.Options.Queries()
	format := func(v message.MediaType, err error) *lwm2m.ContentFormat {
		if err != nil {
			return nil
		}
		f := lwm2m.ContentFormat(v)
		return &f
	}
	out.Format, out.Accept = format(m.Options.ContentFormat()), format(m.Options.Accept())
	if o, err := m.Options.Observe(); err == nil {
		out.Observe = &o
	}
	if len(m.Payload) > 0 {
		out.Payload = bytes.Clone(m.Payload)
	}
	return out
}

func unknownUDPTransport(t UDPTransport) error {
	return fmt.Errorf("coap: unknown UDP transport %q", string(t))
}
