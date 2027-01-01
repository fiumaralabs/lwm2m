// Package dtlscoap runs go-coap over github.com/pion/dtls/v4. go-coap's
// own DTLS helpers (net.NewDTLSListener, dtls.Dial, dtls.Client) are typed
// against pion/dtls/v3, but its DTLS server only needs a Listener that
// yields net.Conns, and its client is built from exported parts, so these
// few functions are all v4 needs.
//
// The listener has its own UDP demux (demux.go), which upstream pion does
// not do (interop/upstream-pion.md).
package dtlscoap

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"sync"
	"sync/atomic"
	"time"

	coapdtls "github.com/plgd-dev/go-coap/v3/dtls"
	"github.com/plgd-dev/go-coap/v3/dtls/server"
	"github.com/plgd-dev/go-coap/v3/message"
	"github.com/plgd-dev/go-coap/v3/message/pool"
	coapnet "github.com/plgd-dev/go-coap/v3/net"
	"github.com/plgd-dev/go-coap/v3/net/blockwise"
	"github.com/plgd-dev/go-coap/v3/net/monitor/inactivity"
	"github.com/plgd-dev/go-coap/v3/options"
	"github.com/plgd-dev/go-coap/v3/udp"
	udpClient "github.com/plgd-dev/go-coap/v3/udp/client"
	udpServer "github.com/plgd-dev/go-coap/v3/udp/server"

	lwm2mdtls "github.com/fiumaralabs/lwm2m/security/dtls"
	"github.com/pion/dtls/v4"
	"github.com/pion/dtls/v4/pkg/crypto/ciphersuite"
	"github.com/pion/dtls/v4/pkg/protocol"
)

// Config configures a Listener.
type Config struct {
	Options []dtls.ServerOption
	// CIDLength is the length of the Connection IDs the server assigns
	// (RFC 9146, RFC 9147 §9); 0 disables CID. The listener owns CID
	// generation, so a dtls.WithConnectionID in Options is overridden.
	CIDLength int
	// OnAccept tracks a connection before its handshake can begin.
	OnAccept func(io.Closer)
	// OnHandshake reports the established identity (empty for non-PSK).
	OnHandshake func(io.Closer, string)
	// OnConnClose releases any state associated with that connection.
	OnConnClose func(io.Closer)
}

// Listener is a DTLS listener for go-coap's dtls Server.Serve, the
// counterpart of go-coap's net.DTLSListener.
type Listener struct {
	d      *demux
	cfg    Config
	closed atomic.Bool
}

// Listen listens for DTLS on a UDP address ("udp", "udp4" or "udp6").
func Listen(network, addr string, cfg Config) (*Listener, error) {
	if _, err := dtls.NewListener(nil, cfg.Options...); err != nil { // validates the options
		return nil, fmt.Errorf("cannot create dtls listener: %w", err)
	}
	a, err := net.ResolveUDPAddr(network, addr)
	if err != nil {
		return nil, fmt.Errorf("cannot resolve address: %w", err)
	}
	pc, err := net.ListenUDP(network, a)
	if err != nil {
		return nil, fmt.Errorf("cannot create dtls listener: %w", err)
	}
	return &Listener{d: newDemux(pc, cfg.CIDLength), cfg: cfg}, nil
}

// AcceptWithContext returns the next connection; its handshake runs when
// go-coap calls HandshakeContext on it.
func (l *Listener) AcceptWithContext(ctx context.Context) (net.Conn, error) {
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-l.d.done:
			return nil, coapnet.ErrListenerIsClosed
		case pc := <-l.d.accept:
			if l.cfg.OnAccept != nil {
				l.cfg.OnAccept(pc)
			}
			opts := l.cfg.Options[:len(l.cfg.Options):len(l.cfg.Options)]
			if l.cfg.CIDLength > 0 {
				opts = append(opts, dtls.WithConnectionID(func() []byte { return l.d.newCID(pc) }, dtls.CIDPathMigrationUnsafe))
			}
			dc, err := dtls.Server(pc, pc.raddr, opts...)
			if err != nil {
				_ = pc.Close()
				if l.cfg.OnConnClose != nil {
					l.cfg.OnConnClose(pc)
				}
				continue
			}
			return &Conn{Conn: dc, pc: pc, onClose: l.cfg.OnConnClose, onHandshake: l.cfg.OnHandshake}, nil
		}
	}
}

// Close stops the listener and closes its connections.
func (l *Listener) Close() error {
	if !l.closed.CompareAndSwap(false, true) {
		return nil
	}
	return l.d.close()
}

// Addr is the local address.
func (l *Listener) Addr() net.Addr { return l.d.pc.LocalAddr() }

// DefaultMaxPendingHandshakes is how many DTLS or TLS handshakes a listener
// runs at once by default. At the limit go-coap cancels the oldest to admit a
// new one, so the limit has to hold a fleet that reconnects after a server
// restart: with handshakes of 10 s on a slow link, 8192 admits about 800
// devices per second (go-coap's own default of 1024: 100). It also bounds a
// flood of ClientHellos from spoofed addresses: each was measured to hold about
// 55 KB, for up to 30 s, so about 450 MB per listener at the limit.
const DefaultMaxPendingHandshakes = 8192

// MaxPendingHandshakes is the go-coap server option for a limit of n; the
// default applies if n is not positive.
func MaxPendingHandshakes(n int) options.MaxPendingHandshakesOpt {
	if n <= 0 {
		n = DefaultMaxPendingHandshakes
	}
	return options.WithMaxPendingHandshakes(uint32(min(uint64(n), math.MaxUint32)))
}

// DefaultMaxPeers is how many addresses a plain UDP listener of the
// Bootstrap-Server or the firmware server keeps a connection for by default.
// Their clients never register, so all of them count.
const DefaultMaxPeers = 10_000

// peerIdle is how long a peer must be silent before MaxPeers may close it.
const peerIdle = time.Second

// MaxPeers limits a go-coap UDP server to n connections; the default applies if
// n is not positive. At the limit an idle connection without a request in
// flight is closed to admit a new address.
func MaxPeers(n int) udpServer.Option {
	if n <= 0 {
		n = DefaultMaxPeers
	}
	return maxPeers(min(uint64(n), math.MaxUint32))
}

type maxPeers uint32

func (n maxPeers) UDPServerApply(cfg *udpServer.Config) {
	cfg.MaxConnections, cfg.EvictIdleConnectionsAfter = uint32(n), peerIdle
}

// Conn is a server-side DTLS connection of a Listener.
type Conn struct {
	*dtls.Conn
	pc            *packetConn
	onClose       func(io.Closer)
	onHandshake   func(io.Closer, string)
	handshakeOnce sync.Once
	closeOnce     sync.Once
}

// ConnectionKey identifies the underlying connection used by handshake callbacks.
func (c *Conn) ConnectionKey() io.Closer { return c.pc }

// writeTimeout bounds a write, as go-coap's default WriteTimeout does.
const writeTimeout = 5 * time.Second

// SetWriteDeadline does nothing: Write sets its own deadline. go-coap moves
// the deadline to the present when the request that is being written ends, for
// example because its caller gave up, and closes the connection when the write
// then fails. The end of a request must only end the wait for its response.
func (c *Conn) SetWriteDeadline(time.Time) error { return nil }

// Write sends b as one record. If that takes longer than writeTimeout it
// fails, and go-coap closes the connection. go-coap runs one Write at a time.
func (c *Conn) Write(b []byte) (int, error) {
	if err := c.Conn.SetWriteDeadline(time.Now().Add(writeTimeout)); err != nil {
		return 0, err
	}
	defer func() { _ = c.Conn.SetWriteDeadline(time.Time{}) }()
	return c.Conn.Write(b)
}

// HandshakeContext runs the handshake, then lets the connection take over
// its address if it replaces an association (demux).
func (c *Conn) HandshakeContext(ctx context.Context) error {
	if err := c.Conn.HandshakeContext(ctx); err != nil {
		return err
	}
	select {
	case <-c.pc.closed:
		return net.ErrClosed
	default:
	}
	if st, ok := c.ConnectionState(); ok && c.onHandshake != nil {
		c.handshakeOnce.Do(func() { c.onHandshake(c.pc, string(st.IdentityHint)) })
	}
	c.pc.d.handshakeComplete(c.pc)
	return nil
}

// Close releases the DTLS association and its tracking state.
func (c *Conn) Close() error {
	err := c.Conn.Close()
	c.closeOnce.Do(func() {
		if c.onClose != nil {
			c.onClose(c.pc)
		}
	})
	return err
}

// Dial is go-coap's dtls.Dial for pion/dtls v4. The handshake runs on
// first use.
func Dial(target string, dtlsOpts []dtls.ClientOption, opts ...udp.Option) (*udpClient.Conn, error) {
	a, err := net.ResolveUDPAddr("udp", target)
	if err != nil {
		return nil, err
	}
	conn, err := dtls.Dial("udp", a, dtlsOpts...)
	if err != nil {
		return nil, err
	}
	return Client(conn, append(opts, options.WithCloseSocket())...), nil
}

// Client is go-coap's dtls.Client (v3.5.4) for a pion/dtls v4 connection.
func Client(conn *dtls.Conn, opts ...udp.Option) *udpClient.Conn {
	cfg := coapdtls.DefaultConfig
	for _, o := range opts {
		o.UDPClientApply(&cfg)
	}
	if cfg.Errors == nil {
		cfg.Errors = func(error) {}
	}
	if cfg.CreateInactivityMonitor == nil {
		cfg.CreateInactivityMonitor = func() udpClient.InactivityMonitor {
			return inactivity.NewNilMonitor[*udpClient.Conn]()
		}
	}
	if cfg.MessagePool == nil {
		cfg.MessagePool = pool.New(0, 0)
	}
	errorsFunc := cfg.Errors
	cfg.Errors = func(err error) {
		if coapnet.IsCancelOrCloseError(err) {
			return
		}
		errorsFunc(fmt.Errorf("dtls: %v: %w", conn.RemoteAddr(), err))
	}
	createBlockWise := func(*udpClient.Conn) *blockwise.BlockWise[*udpClient.Conn] { return nil }
	if cfg.BlockwiseEnable {
		createBlockWise = func(cc *udpClient.Conn) *blockwise.BlockWise[*udpClient.Conn] {
			return blockwise.New(cc, cfg.BlockwiseTransferTimeout, cfg.Errors,
				func(token message.Token) (*pool.Message, bool) { return cc.GetObservationRequest(token) })
		}
	}
	session := server.NewSession(cfg.Ctx, coapnet.NewConn(conn), cfg.MaxMessageSize, cfg.MTU, cfg.CloseSocket)
	cc := udpClient.NewConnWithOpts(session, &cfg,
		udpClient.WithBlockWise(createBlockWise),
		udpClient.WithInactivityMonitor(cfg.CreateInactivityMonitor()),
		udpClient.WithRequestMonitor(cfg.RequestMonitor),
	)
	cfg.PeriodicRunner(func(now time.Time) bool {
		cc.CheckExpirations(now)
		return cc.Context().Err() == nil
	})
	go func() {
		if err := cc.Run(); err != nil {
			cfg.Errors(err)
		}
	}()
	return cc
}

// CipherSuites are the suites a listener accepts by default: the LwM2M
// mandatory PSK and ECDHE_ECDSA suites (0xC023 from security/dtls), more
// AEAD suites, and TLS_AES_128_GCM_SHA256 for DTLS 1.3.
func CipherSuites() []ciphersuite.ID {
	return []ciphersuite.ID{
		ciphersuite.TLS_PSK_WITH_AES_128_CCM_8,
		ciphersuite.TLS_PSK_WITH_AES_128_CBC_SHA256,
		ciphersuite.TLS_ECDHE_ECDSA_WITH_AES_128_CCM_8,
		lwm2mdtls.TLS_ECDHE_ECDSA_WITH_AES_128_CBC_SHA256,
		ciphersuite.TLS_PSK_WITH_AES_128_CCM,
		ciphersuite.TLS_PSK_WITH_AES_128_GCM_SHA256,
		ciphersuite.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256,
		ciphersuite.TLS_AES_128_GCM_SHA256,
	}
}

// PSKLookup returns the key of a PSK identity, or an error if there is none.
type PSKLookup func(identity []byte) ([]byte, error)

// WithPSKLookup is dtls.WithPSK for a server that looks keys up by identity.
// A DTLS 1.2 client sends one identity; a DTLS 1.3 client may offer several,
// and the first known one is used. With none known the handshake is aborted.
func WithPSKLookup(lookup PSKLookup) dtls.Option {
	return dtls.WithPSK(nil, func(identities [][]byte) (*dtls.PSK, error) {
		err := errNoPSKIdentity
		for _, id := range identities {
			var key []byte
			if key, err = lookup(id); err == nil {
				return &dtls.PSK{Identity: id, Key: key}, nil
			}
		}
		return nil, err
	})
}

var errNoPSKIdentity = errors.New("dtlscoap: no PSK identity offered")

// WithClientPSK is dtls.WithPSK for a client with one identity and key.
func WithClientPSK(identity, key []byte) dtls.Option {
	return dtls.WithPSK(func() ([]dtls.PSK, error) {
		return []dtls.PSK{{Identity: identity, Key: key}}, nil
	}, nil)
}

// ServerConfig is a listener Config with the defaults: psk (if not nil)
// as the PSK lookup, CipherSuites, DTLS 1.2 and 1.3 (pion negotiates),
// then opts, which win over the defaults except for the session store.
// PSK-capable listeners never cache sessions, including for certificate clients:
// reconnects perform a full handshake against current credentials. Certificate-only
// listeners cache sessions when sessionTTL > 0. CID is unaffected.
func ServerConfig(opts []dtls.ServerOption, cidLength int, sessionTTL time.Duration, psk PSKLookup) Config {
	defaults := []dtls.ServerOption{
		dtls.WithCipherSuites(CipherSuites()...),
		dtls.WithCustomCipherSuites(lwm2mdtls.Custom),
		dtls.WithMaxVersion(protocol.Version1_3),
	}
	if psk != nil {
		defaults = append(defaults, WithPSKLookup(psk))
	}
	cfg := Config{CIDLength: cidLength}
	if psk == nil && sessionTTL > 0 {
		defaults = append(defaults, dtls.WithSessionStore(NewSessionStore(sessionTTL, 100_000, time.Now)))
	}
	cfg.Options = append(defaults, opts...)
	if psk != nil {
		cfg.Options = append(cfg.Options, dtls.WithSessionStore(nil))
	}
	return cfg
}
