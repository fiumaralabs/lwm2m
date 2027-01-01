// Package coap connects a server.Server to CoAP: binding U over UDP
// (NoSec, RFC 7252) and DTLS 1.2/1.3 (PSK, X.509, Connection ID), and
// binding T over TCP, TLS and WebSockets (RFC 8323). It also holds the
// Server's OSCORE layer (T §5.4, RFC 8613), which protects LwM2M traffic
// on these bindings and, through CoAPWire, on SMS.
//
// A Binding owns the listeners and the per-connection state: peers,
// responses that must precede the core's follow-up actions (GEN-10),
// Block1 reassembly, and the sessions it keeps open for registered
// clients. Everything LwM2M is done by the core through
// Server.HandleUplink and Peer.Exchange.
//
//	srv := server.New(server.Config{})
//	cb := coap.New(srv)
//	cb.ListenUDP(":5683")
//	cb.ListenDTLS(":5684", coap.DTLSConfig{})
//	defer srv.Close()
//	defer cb.Close() // listeners first, then the core
package coap

import (
	"bytes"
	"container/list"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log"
	"math/bits"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/internal/coapudp"
	"github.com/fiumaralabs/lwm2m/internal/dtlscoap"
	"github.com/fiumaralabs/lwm2m/server"
	piondtls "github.com/pion/dtls/v4"
	"github.com/pion/dtls/v4/pkg/crypto/ciphersuite"
	coapdtls "github.com/plgd-dev/go-coap/v3/dtls"
	dtlsServer "github.com/plgd-dev/go-coap/v3/dtls/server"
	"github.com/plgd-dev/go-coap/v3/message"
	"github.com/plgd-dev/go-coap/v3/message/codes"
	"github.com/plgd-dev/go-coap/v3/message/pool"
	"github.com/plgd-dev/go-coap/v3/mux"
	"github.com/plgd-dev/go-coap/v3/net/blockwise"
	"github.com/plgd-dev/go-coap/v3/options"
	"github.com/plgd-dev/go-coap/v3/options/config"
	"github.com/plgd-dev/go-coap/v3/udp/client"
)

const (
	// BlockSZX is the block size of downlink block-wise transfers: 512
	// bytes (SZX 5), Californium's default. A 1024-byte Block1 over DTLS
	// with CID is a 1087-byte datagram, which constrained clients drop
	// before CoAP sees it (Zephyr interop test_blockwise_*: 1 KiB of RX
	// buffers); a client asking for smaller blocks still gets them.
	BlockSZX = 0x5

	optRequestTag = message.OptionID(292) // RFC 9175
)

func newRequestTag() []byte {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return b
}

var errEmptyResponse = errors.New("coap: client answered with an empty message")

// abortNotification skips go-coap's ACK and response cache on failed receipt.
// processUDP recovers only this sentinel; unrelated panics are not suppressed.
type abortNotification struct{}

// coapPeer is the Peer of one CoAP session (binding U, or T for TCP).
type coapPeer struct {
	b         *Binding
	cc        mux.Conn
	binding   string
	guard     *pskSession
	blockSize int
	protected protectedPeers // OSCORE peers on this session (keepconn.go)

	limit        *peerLimit    // of its UDP or DTLS listener; set before the first message
	unregistered *list.Element // in limit.idle; it, closing and closed are guarded by limit.mu
	closing      bool          // chosen to be closed: takes no more messages
	closed       bool
}

type pskEpoch struct {
	mu    sync.RWMutex
	value uint64
}
type pskSession struct {
	epoch   *pskEpoch
	value   uint64
	missing bool
}

func (p *coapPeer) Guard(commit func() error) error {
	if p.guard == nil {
		return commit()
	}
	if p.guard.missing {
		return server.ErrPeerRevoked
	}
	p.guard.epoch.mu.RLock()
	defer p.guard.epoch.mu.RUnlock()
	if p.guard.value != p.guard.epoch.value {
		return server.ErrPeerRevoked
	}
	return commit()
}

func (p *coapPeer) Context() context.Context  { return p.cc.Context() }
func (p *coapPeer) Identity() server.Identity { return IdentityOf(p.cc.NetConn(), p.cc.RemoteAddr()) }
func (p *coapPeer) RemoteAddr() net.Addr      { return p.cc.RemoteAddr() }
func (p *coapPeer) Binding() string           { return p.binding }

func (p *coapPeer) Exchange(ctx context.Context, req *server.Message) (*server.Message, error) {
	m := p.cc.AcquireMessage(ctx)
	// Not released to the pool: go-coap's block-wise cache can still read a sent message after Do/WriteMessage returns (data race on Reset).
	if err := toPool(m, req); err != nil {
		return nil, err
	}
	m.SetType(message.Confirmable) // GEN-03; Anjay Lite drops NON requests (C12)
	if len(req.Payload) > p.blockSize {
		// Request-Tag (RFC 9175 §3) on every block of a block-wise request
		// stops block interchange between transfers (GEN-07). go-coap copies
		// the request's options onto each block.
		m.SetOptionBytes(optRequestTag, newRequestTag())
	}
	res, err := p.b.do(p.cc, m)
	if err != nil {
		return nil, err
	}
	defer p.cc.ReleaseMessage(res)
	if res.Code() == codes.Empty {
		// An empty message carries no response; one with our token is
		// malformed (RFC 7252 §4.1).
		return nil, errEmptyResponse
	}
	return FromPool(res)
}

// toPool copies a Message into a go-coap message.
func toPool(m *pool.Message, req *server.Message) error {
	m.SetCode(req.Code)
	if err := m.SetPath(req.Path); err != nil {
		return err
	}
	for _, q := range req.Query {
		m.AddQuery(q)
	}
	if req.Token != nil {
		m.SetToken(req.Token)
	}
	if req.Observe != nil {
		m.SetObserve(*req.Observe)
	}
	if req.Accept != nil {
		m.SetAccept(message.MediaType(*req.Accept))
	}
	if req.Format != nil {
		m.SetContentFormat(message.MediaType(*req.Format))
	}
	for _, l := range req.Location {
		m.AddOptionString(message.LocationPath, l)
	}
	if req.Payload != nil {
		m.SetBody(bytes.NewReader(req.Payload))
	}
	return nil
}

// FromPool copies a go-coap message into a Message.
func FromPool(m *pool.Message) (*server.Message, error) {
	out := &server.Message{Code: m.Code(), Token: append([]byte(nil), m.Token()...)}
	if message.ValidateMID(m.MessageID()) {
		mid := uint16(m.MessageID())
		out.MessageID = &mid
	}
	if p, err := m.Options().Path(); err == nil {
		out.Path = "/" + strings.TrimPrefix(p, "/")
	} else {
		out.Path = "/"
	}
	out.Query, _ = m.Options().Queries()
	if cf, err := m.ContentFormat(); err == nil {
		f := lwm2m.ContentFormat(cf)
		out.Format = &f
	}
	if a, err := m.Options().Accept(); err == nil {
		f := lwm2m.ContentFormat(a)
		out.Accept = &f
	}
	if o, err := m.Observe(); err == nil {
		out.Observe = &o
	}
	if lp, err := m.Options().LocationPath(); err == nil && lp != "" {
		out.Location = strings.Split(strings.Trim(lp, "/"), "/")
	}
	if m.Body() != nil {
		b, err := io.ReadAll(m.Body())
		if err != nil {
			return nil, err
		}
		out.Payload = b
	}
	return out, nil
}

// Binding serves the CoAP bindings of one Server.
type Binding struct {
	srv        *server.Server
	router     *mux.Router
	dtlsRouter *mux.Router

	mu        sync.Mutex
	servers   []*dtlsServer.Server // UDP and DTLS
	closers   []func() error
	closed    bool
	closeDone chan struct{}
	closeErr  error
	handlers  sync.WaitGroup

	peers           sync.Map // mux.Conn -> *coapPeer
	pskMu           sync.Mutex
	pskConns        map[io.Closer]string      // empty identity means handshake in progress
	epochs          map[string]*pskEpoch      // protected by pskMu
	sessions        map[io.Closer]*pskSession // protected by pskMu
	afterHook       func()                    // test completion seam
	amu             sync.Mutex
	afters          map[mux.Conn][]func()
	oscore          atomic.Pointer[OSCORE] // set by EnableOSCORE (oscore.go)
	held            heldConns              // keeps sessions of registered clients open (keepconn.go)
	block1          block1Assembler        // client Block1 reassembly (block1.go)
	observing       sync.Map               // observeKey of Observe requests without a response yet (notification.go)
	transfers       transfers              // of large notifications (transfers.go)
	blockReqs       sync.Map               // observeKey of their requests
	maxWSMessage    int64
	maxHandshakes   int // pending DTLS or TLS handshakes per listener
	maxPeers        int // without a registration, per UDP or DTLS listener
	onDTLSHandshake func()
	onInboundCON    func(net.Addr, uint16)

	udpTransport UDPTransport
	lean         []*coapudp.Listener // protected by mu
	onDuplicate  func()
	onRefused    func(reason string)
}

// Option configures a Binding before its listeners are started.
type Option func(*Binding)

// WithInboundCONCallback observes inbound UDP and DTLS confirmable messages,
// except on the lean UDP transport (see WithInboundDuplicateCallback). The
// callback may run concurrently and must not retain the message.
func WithInboundCONCallback(fn func(net.Addr, uint16)) Option {
	return func(b *Binding) { b.onInboundCON = fn }
}

// WithDTLSHandshakeCallback records successful handshakes without peer labels.
// Configure the binding before starting its listeners.
func WithDTLSHandshakeCallback(fn func()) Option {
	return func(b *Binding) { b.onDTLSHandshake = fn }
}

// WithMaxBlock1Body sets the maximum reassembled body in bytes. Non-positive
// values retain the 1 MiB default. Values above 2^32-1 are clamped to Size1's range.
func WithMaxBlock1Body(n int) Option {
	return func(b *Binding) {
		if n > 0 {
			b.block1.maxBody = min(uint64(n), uint64(^uint32(0)))
		}
	}
}

// WithMaxWebSocketMessage sets the inbound message cap in bytes. Non-positive
// values retain the 1 MiB default. Values above 2^32-5 are clamped to leave
// room for the converted TCP framing.
func WithMaxWebSocketMessage(n int64) Option {
	return func(b *Binding) {
		if n > 0 {
			b.maxWSMessage = min(n, int64(^uint32(0))-4)
		}
	}
}

// WithMaxPendingHandshakes sets how many unfinished handshakes each DTLS and
// TLS listener allows. At the limit the oldest is cancelled to admit a new
// one. Non-positive values retain the default of 8192.
func WithMaxPendingHandshakes(n int) Option {
	return func(b *Binding) { b.maxHandshakes = n }
}

// DefaultMaxUnregisteredPeers is how many peers without a registration a UDP
// or DTLS listener keeps by default.
const DefaultMaxUnregisteredPeers = 100_000

// WithMaxUnregisteredPeers sets how many peers (addresses, or DTLS sessions)
// without a registration each UDP and DTLS listener keeps. At the limit the
// longest idle one is closed to admit a new one. Registered peers do not count
// and are never closed for it. Non-positive values retain
// DefaultMaxUnregisteredPeers.
func WithMaxUnregisteredPeers(n int) Option {
	return func(b *Binding) {
		if n > 0 {
			b.maxPeers = n
		}
	}
}

// New returns a Binding for srv. Call Listen* to start serving.
func New(srv *server.Server, opts ...Option) *Binding {
	b := &Binding{srv: srv, maxWSMessage: 1 << 20, maxPeers: DefaultMaxUnregisteredPeers, udpTransport: DefaultUDPTransport,
		transfers: transfers{current: map[string]*transfer{}, waiting: map[*client.Conn][]*transfer{}}}
	for _, opt := range opts {
		opt(b)
	}
	b.router = mux.NewRouter()
	b.router.DefaultHandle(mux.HandlerFunc(b.serveCoAP))
	b.dtlsRouter = mux.NewRouter()
	b.dtlsRouter.DefaultHandle(mux.HandlerFunc(b.serveCoAP))
	return b
}

// MountDTLS registers a route only on DTLS listeners. Call before ListenDTLS.
func (b *Binding) MountDTLS(path string, h mux.Handler) error {
	return b.dtlsRouter.Handle(path, h)
}

// requestTimeout bounds block-wise transfers: the core's RequestTimeout.
func (b *Binding) requestTimeout() time.Duration { return b.srv.Config().RequestTimeout }

func (b *Binding) blockSZX() blockwise.SZX {
	return blockwise.SZX(bits.TrailingZeros(uint(b.srv.Config().BlockSize)) - 4)
}

// ListenUDP serves CoAP over plain UDP (NoSec, T §5.3) on addr and returns
// the bound address.
func (b *Binding) ListenUDP(addr string) (net.Addr, error) {
	switch b.udpTransport {
	case UDPGoCoAP:
	case UDPLean:
		return b.listenLean(addr)
	default:
		return nil, unknownUDPTransport(b.udpTransport)
	}
	limit := &peerLimit{max: b.maxPeers}
	l, err := newUDPListener(addr, b.observedOverUDP, limit.reserve)
	if err != nil {
		return nil, err
	}
	srv := coapdtls.NewServer( // without DTLS, see udpListener
		options.WithOnNewConn(b.newUDPPeer(limit)),
		options.WithMTU(0), // no read buffer per device: udpConn.Read returns no data
		options.WithErrors(func(err error) { log.Printf("coap: udp: %v", errors.Unwrap(err)) }),
		options.WithMux(b.gate(b.whole(b.router))),
		options.WithBlockwise(true, b.blockSZX(), b.requestTimeout()),
		options.WithProcessReceivedMessageFunc(b.processUDP),
		options.WithOSCOREProxy(),     // OSCORE is ours (oscore.go)
		options.WithMaxConnections(0), // every registered device holds one; see peerLimit
		b.monitor(),
	)
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		_ = l.Close()
		return nil, net.ErrClosed
	}
	b.servers = append(b.servers, srv)
	b.closers = append(b.closers, l.Close)
	b.mu.Unlock()
	go func() { _ = srv.Serve(l) }()
	return l.sock.LocalAddr(), nil
}

// DTLSConfig configures a DTLS listener. By default, PSK credentials are
// resolved from the security store by identity; Options can override this lookup.
type DTLSConfig struct {
	// Options go to pion/dtls after the listener's defaults (PSK lookup,
	// DTLSCipherSuites, DTLS 1.2 and 1.3); a later option wins except
	// WithSessionStore, which is ignored. WithPSK overrides the default
	// security-store lookup; custom PSK sources must call RevokePSKIdentity
	// when their credentials change to close sessions. Credential changes also
	// cancel all in-flight handshakes, regardless of identity or security mode.
	// Resumption is disabled for both PSK and certificate clients.
	Options []piondtls.ServerOption
	// CIDLength is the length of the Connection ID the server assigns
	// (RFC 9146, CID-01). 0 disables CID; default 8.
	CIDLength int
	// DisableCID turns Connection ID support off.
	DisableCID bool
	// SessionTTL is ignored by ListenDTLS: its PSK-enabled listener disables
	// DTLS session resumption, including for certificate clients.
	SessionTTL time.Duration
}

// DTLSCipherSuites are the suites a DTLS listener accepts by default.
// SEC-04: TLS_PSK_WITH_AES_128_CCM_8 and TLS_PSK_WITH_AES_128_CBC_SHA256;
// SEC-10: ECDHE_ECDSA with AES_128_CCM_8 and AES_128_CBC_SHA256 (0xC023,
// security/dtls); further AEAD suites (SEC-17); and TLS_AES_128_GCM_SHA256
// for DTLS 1.3 (TLS13-01).
func DTLSCipherSuites() []ciphersuite.ID { return dtlscoap.CipherSuites() }

// CIDLen is the Connection ID length dc asks for: 0 when disabled.
func (dc DTLSConfig) CIDLen() int {
	switch {
	case dc.DisableCID:
		return 0
	case dc.CIDLength == 0:
		return 8
	}
	return dc.CIDLength
}

// ListenDTLS serves CoAP over DTLS 1.2 and 1.3 on addr.
func (b *Binding) ListenDTLS(addr string, dc DTLSConfig) (net.Addr, error) {
	cfg := dtlscoap.ServerConfig(dc.Options, dc.CIDLen(), dc.SessionTTL, b.pskLookup)
	cfg.OnAccept = func(conn io.Closer) {
		b.pskMu.Lock()
		defer b.pskMu.Unlock()
		if b.pskConns == nil {
			b.pskConns = make(map[io.Closer]string)
		}
		// The identity is not available until the handshake completes. Cancel
		// all in-flight handshakes on revocation, including custom PSK sources.
		b.pskConns[conn] = ""
	}
	cfg.OnHandshake = func(conn io.Closer, identity string) {
		if b.onDTLSHandshake != nil {
			b.onDTLSHandshake()
		}
		b.pskMu.Lock()
		defer b.pskMu.Unlock()
		if _, tracked := b.pskConns[conn]; tracked {
			if identity == "" {
				delete(b.pskConns, conn)
			} else {
				b.pskConns[conn] = identity
				if b.epochs == nil {
					b.epochs = map[string]*pskEpoch{}
				}
				e := b.epochs[identity]
				if e == nil {
					e = &pskEpoch{}
					b.epochs[identity] = e
				}
				e.mu.RLock()
				v := e.value
				e.mu.RUnlock()
				if b.sessions == nil {
					b.sessions = map[io.Closer]*pskSession{}
				}
				b.sessions[conn] = &pskSession{epoch: e, value: v}
			}
		}
	}
	cfg.OnConnClose = func(conn io.Closer) {
		b.pskMu.Lock()
		delete(b.pskConns, conn)
		delete(b.sessions, conn)
		b.pskMu.Unlock()
	}
	l, err := dtlscoap.Listen("udp", addr, cfg)
	if err != nil {
		return nil, err
	}
	srv := coapdtls.NewServer(
		options.WithOnNewConn(b.newDTLSPeer(&peerLimit{max: b.maxPeers})),
		options.WithMux(b.gate(b.whole(b.dtlsRouter))),
		options.WithBlockwise(true, b.blockSZX(), b.requestTimeout()),
		options.WithProcessReceivedMessageFunc(b.processUDP),
		options.WithOSCOREProxy(),     // OSCORE is ours (oscore.go)
		options.WithMaxConnections(0), // every registered device holds one; see peerLimit
		dtlscoap.MaxPendingHandshakes(b.maxHandshakes),
		b.monitor(),
	)
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		_ = l.Close()
		return nil, net.ErrClosed
	}
	b.servers = append(b.servers, srv)
	b.closers = append(b.closers, l.Close)
	b.mu.Unlock()
	go func() { _ = srv.Serve(l) }()
	return l.Addr(), nil
}

// pskLookup resolves the pre-shared key for a PSK identity (SEC-05).
func (b *Binding) pskLookup(identity []byte) ([]byte, error) {
	si, ok := b.srv.Security().ByPSKIdentity(string(identity))
	if !ok || len(si.PSKKey) == 0 {
		return nil, fmt.Errorf("coap: unknown PSK identity")
	}
	return si.PSKKey, nil
}

// RevokePSKIdentity closes established sessions for identity and cancels all
// in-flight handshakes. Custom PSK sources must call this after changes.
func (b *Binding) RevokePSKIdentity(identity string) {
	b.pskMu.Lock()
	defer b.pskMu.Unlock()
	if b.epochs == nil {
		b.epochs = map[string]*pskEpoch{}
	}
	e := b.epochs[identity]
	if e == nil {
		e = &pskEpoch{}
		b.epochs[identity] = e
	}
	e.mu.Lock()
	e.value++
	e.mu.Unlock()
	for conn, id := range b.pskConns {
		if id == identity || id == "" {
			delete(b.pskConns, conn)
			_ = conn.Close()
		}
	}
}

// gate prevents new datagram handlers from entering after shutdown starts.
func (b *Binding) gate(next mux.Handler) mux.Handler {
	return mux.HandlerFunc(func(w mux.ResponseWriter, m *mux.Message) {
		b.mu.Lock()
		if b.closed {
			b.mu.Unlock()
			return
		}
		b.handlers.Add(1)
		b.mu.Unlock()
		defer b.handlers.Done()
		next.ServeCOAP(w, m)
	})
}

// whole gives next notifications as received and requests with their whole
// body: it undoes wrapNotification and takeBlock1.
func (b *Binding) whole(next mux.Handler) mux.Handler {
	return mux.HandlerFunc(func(w mux.ResponseWriter, m *mux.Message) {
		unwrapNotification(m.Message)
		if b.block1.handle(w, m) || b.completeNotification(w, m) {
			return // 2.31 Continue, an error, or more blocks to fetch
		}
		next.ServeCOAP(w, m)
	})
}

// Close stops all listeners and waits for active datagram handlers.
// It does not close the Server.
func (b *Binding) Close() error { return b.Shutdown(context.Background()) }

// Shutdown stops listeners and waits for active datagram handlers, bounded by ctx.
// If ctx expires, shutdown continues and a later call can wait for completion.
func (b *Binding) Shutdown(ctx context.Context) error {
	b.mu.Lock()
	if !b.closed {
		for _, l := range b.lean {
			l.Stop() // does not wait
		}
		b.closed = true
		b.closeDone = make(chan struct{})
		servers, closers, lean := b.servers, b.closers, b.lean
		go func() {
			for _, s := range servers {
				s.Stop()
			}
			var errs []error
			for _, c := range closers {
				if err := c(); err != nil && !errors.Is(err, net.ErrClosed) {
					errs = append(errs, err)
				}
			}
			b.handlers.Wait()
			for _, l := range lean {
				errs = append(errs, l.Wait())
			}
			b.closeErr = errors.Join(errs...)
			close(b.closeDone)
		}()
	}
	done := b.closeDone
	b.mu.Unlock()
	select {
	case <-done:
		return b.closeErr
	case <-ctx.Done():
		return ctx.Err()
	}
}

// IdentityOf extracts the authenticated identity of a (D)TLS, TCP or UDP
// connection. Bindings and the Bootstrap-Server share it. A TLS session is
// X.509 when the handshake verified the client certificate (CN as
// endpoint), else NoSec: Go's crypto/tls has neither PSK nor raw public
// keys (RFC 7250).
func IdentityOf(nc net.Conn, remote net.Addr) server.Identity {
	if wc, ok := nc.(interface{ wsIdentity() server.Identity }); ok {
		return wc.wsIdentity()
	}
	if tc, ok := nc.(*tls.Conn); ok {
		if st := tc.ConnectionState(); len(st.VerifiedChains) > 0 {
			leaf := st.PeerCertificates[0]
			return server.Identity{Mode: server.ModeX509, CertCN: leaf.Subject.CommonName, Cert: leaf}
		}
	}
	dc, ok := nc.(interface{ ConnectionState() (piondtls.State, bool) }) // *dtlscoap.Conn, *piondtls.Conn
	if !ok {
		return server.Identity{Mode: server.ModeNoSec, Addr: remote.String()}
	}
	st, ok := dc.ConnectionState()
	if !ok {
		return server.Identity{Mode: server.ModeNoSec, Addr: remote.String()}
	}
	if len(st.IdentityHint) > 0 {
		return server.Identity{Mode: server.ModePSK, PSKIdentity: string(st.IdentityHint)}
	}
	if len(st.PeerCertificates) > 0 {
		if c, err := x509.ParseCertificate(st.PeerCertificates[0]); err == nil {
			return server.Identity{Mode: server.ModeX509, CertCN: c.Subject.CommonName, Cert: c}
		}
	}
	return server.Identity{Mode: server.ModeNoSec, Addr: remote.String()}
}

func (b *Binding) peer(cc mux.Conn, binding string) *coapPeer {
	if p, ok := b.peers.Load(cc); ok {
		return p.(*coapPeer)
	}
	candidate := &coapPeer{b: b, cc: cc, binding: binding, blockSize: b.srv.Config().BlockSize}
	if dc, ok := cc.NetConn().(*dtlscoap.Conn); ok && len(candidate.Identity().PSKIdentity) > 0 {
		b.pskMu.Lock()
		candidate.guard = b.sessions[dc.ConnectionKey()]
		if candidate.guard == nil {
			candidate.guard = &pskSession{missing: true}
		}
		b.pskMu.Unlock()
	}
	p, loaded := b.peers.LoadOrStore(cc, candidate)
	if !loaded {
		cc.AddOnClose(func() {
			b.peers.Delete(cc)
			b.block1.forget(cc)
			if candidate.limit != nil {
				candidate.limit.forget(candidate)
			}
		})
	}
	return p.(*coapPeer)
}

func (b *Binding) defer_(cc mux.Conn, f func()) {
	b.amu.Lock()
	if b.afters == nil {
		b.afters = map[mux.Conn][]func(){}
	}
	b.afters[cc] = append(b.afters[cc], f)
	b.amu.Unlock()
}

func (b *Binding) runAfters(cc mux.Conn) {
	b.amu.Lock()
	fs := b.afters[cc]
	delete(b.afters, cc)
	b.amu.Unlock()
	for _, f := range fs {
		f()
	}
}

// serveCoAP is the router's only handler: every incoming CoAP request or
// notification goes through HandleUplink.
func (b *Binding) serveCoAP(w mux.ResponseWriter, m *mux.Message) {
	cc := w.Conn()
	if o := b.oscore.Load(); o != nil && o.intercept(w, m, cc) {
		return // OSCORE layer (T §5.4) handled it
	}
	msg, err := FromPool(m.Message)
	if err != nil {
		return
	}
	if _, udp := cc.(*client.Conn); udp && isResponseCode(msg.Code) && msg.Observe != nil {
		msg.Received = arrivedAt(m.Message)
		if err := b.srv.AcceptNotification(b.peerOf(cc), msg); err != nil {
			panic(abortNotification{})
		}
		return
	}
	resp, after := b.srv.HandleUplink(b.peerOf(cc), msg)
	b.defer_(cc, after)
	if resp == nil {
		return // notification: go-coap sends the empty ACK
	}
	var body io.ReadSeeker
	if resp.Payload != nil {
		body = bytes.NewReader(resp.Payload)
	}
	_ = w.SetResponse(resp.Code, message.TextPlain, body)
	if resp.Format == nil {
		w.Message().Remove(message.ContentFormat)
	} else {
		w.Message().SetContentFormat(message.MediaType(*resp.Format))
	}
	for _, l := range resp.Location {
		w.Message().AddOptionString(message.LocationPath, l)
	}
	block, ok := takenBlock(m.Message)
	if !ok { // TCP
		var err error
		block, err = m.GetOptionUint32(message.Block1)
		ok = err == nil
	}
	if ok {
		w.Message().SetOptionUint32(message.Block1, block) // final block of a Block1 request (RFC 7959 §2.3)
	}
}

// isResponseCode reports a 2.xx-5.xx code (a response, not a request).
func isResponseCode(c codes.Code) bool { return c >= 64 && c < 192 }

// processUDP is go-coap's received-message hook for UDP and DTLS. It
// answers notifications for unknown observations, or without the security of
// their observation, with Reset (OBS-02). After the message is handled (and
// its response written) it runs the handler's deferred actions (GEN-10).
func (b *Binding) processUDP(req *pool.Message, cc *client.Conn, handler config.HandlerFunc[*client.Conn]) {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		cc.ReleaseMessage(req)
		return
	}
	b.handlers.Add(1)
	b.mu.Unlock()
	defer b.handlers.Done()
	if p, ok := b.peers.Load(cc); ok && !p.(*coapPeer).receive() {
		cc.ReleaseMessage(req)
		return // as if lost: a CON is sent again, and gets a new connection
	}
	if b.onInboundCON != nil && req.Type() == message.Confirmable && message.ValidateMID(req.MessageID()) {
		b.onInboundCON(cc.RemoteAddr(), uint16(req.MessageID()))
	}

	if b.refusesNotification(req, cc) {
		rst := cc.AcquireMessage(cc.Context())
		rst.SetType(message.Reset)
		rst.SetCode(codes.Empty)
		rst.SetMessageID(req.MessageID())
		_ = cc.Session().WriteMessage(rst)
		cc.ReleaseMessage(rst)
		cc.ReleaseMessage(req)
		return
	}
	takeBlock1(req)
	if b.isNotification(req, cc) {
		wrapNotification(req, b.srv.Config().Now())
	} else if _, ok := b.blockReqs.Load(observeKey{cc, string(req.Token())}); ok && isResponseCode(req.Code()) {
		takeBlock(req, message.Block2)
	}
	func() {
		defer func() {
			if p := recover(); p != nil {
				if _, ok := p.(abortNotification); !ok {
					panic(p)
				}
			}
		}()
		cc.ProcessReceivedMessageWithHandler(req, handler)
	}()
	b.runAfters(cc)
	if b.afterHook != nil {
		b.afterHook()
	}
}
