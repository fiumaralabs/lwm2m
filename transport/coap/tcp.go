package coap

import (
	"crypto/tls"
	"net"

	"github.com/fiumaralabs/lwm2m/internal/dtlscoap"
	"github.com/fiumaralabs/lwm2m/internal/oscoreopt"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/plgd-dev/go-coap/v3/message"
	"github.com/plgd-dev/go-coap/v3/mux"
	coapnet "github.com/plgd-dev/go-coap/v3/net"
	"github.com/plgd-dev/go-coap/v3/options"
	"github.com/plgd-dev/go-coap/v3/tcp"
	tcpClient "github.com/plgd-dev/go-coap/v3/tcp/client"
	tcpServer "github.com/plgd-dev/go-coap/v3/tcp/server"
)

// Binding T: CoAP over TCP and TLS (RFC 8323, T §6.8.2, TCP-01). go-coap
// sends the CSM first on every connection and answers Ping with Pong
// (RFC 8323 §5.3, §5.4); the LwM2M core is the same as for binding U,
// reached through serveCoAP and HandleUplink.

// tcpPeerKey stores a connection's T *coapPeer in its context. Requests to
// the client go back over this connection (GEN-12).
type tcpPeerKey struct{}

// peerOf returns the Peer of a CoAP connection: its TCP peer, or a U one.
func (b *Binding) peerOf(cc mux.Conn) server.Peer {
	if p, ok := cc.Context().Value(tcpPeerKey{}).(*coapPeer); ok {
		return p
	}
	return b.peer(cc, "U")
}

// WithPort adds the scheme's default port to an addr that has none.
func WithPort(addr, port string) string {
	if _, _, err := net.SplitHostPort(addr); err != nil {
		return net.JoinHostPort(addr, port)
	}
	return addr
}

// ListenTCP serves CoAP over TCP (coap+tcp, NoSec, TCP-02) on addr, port
// 5683 when addr has none, and returns the bound address.
func (b *Binding) ListenTCP(addr string) (net.Addr, error) {
	l, err := coapnet.NewTCPListener("tcp", WithPort(addr, "5683"))
	if err != nil {
		return nil, err
	}
	b.serveTCP(l)
	return l.Addr(), nil
}

// ListenTLS serves CoAP over TLS 1.2/1.3 (coaps+tcp, TCP-02) on addr, port
// 5684 when addr has none. For X.509 clients set ClientAuth to
// tls.RequireAndVerifyClientCert with ClientCAs; only a verified
// certificate is an authenticated identity.
// NextProtos defaults to the ALPN "coap" (RFC 8323 §11.7).
func (b *Binding) ListenTLS(addr string, cfg *tls.Config) (net.Addr, error) {
	cfg = cfg.Clone()
	if len(cfg.NextProtos) == 0 {
		cfg.NextProtos = []string{"coap"}
	}
	l, err := coapnet.NewTLSListener("tcp", WithPort(addr, "5684"), cfg)
	if err != nil {
		return nil, err
	}
	b.serveTCP(l)
	return l.Addr(), nil
}

func (b *Binding) serveTCP(l tcpServer.Listener, wsMax ...uint32) {
	opts := []tcpServer.Option{
		options.WithMux(mux.HandlerFunc(b.serveTCPMessage)),
		oscoreopt.TCP(),
		options.WithBlockwise(true, b.blockSZX(), b.requestTimeout()),
		options.WithMaxConnections(0), // every registered device holds one
		dtlscoap.MaxPendingHandshakes(b.maxHandshakes),
		options.WithOnNewConn(func(cc *tcpClient.Conn) {
			cc.SetContextValue(tcpPeerKey{}, &coapPeer{b: b, cc: cc, binding: "T", blockSize: b.srv.Config().BlockSize})
		}),
	}
	if len(wsMax) > 0 {
		opts = append(opts, options.WithMaxMessageSize(wsMax[0]))
	}
	srv := tcp.NewServer(opts...)
	b.mu.Lock()
	b.closers = append(b.closers, func() error { srv.Stop(); return nil })
	b.mu.Unlock()
	go func() { _ = srv.Serve(l) }()
}

// serveTCPMessage handles every message on a TCP or TLS connection. The
// connection is ordered and reliable, so the Observe value of a
// notification is ignored (RFC 8323 §7.1) and there is no ACK or Reset: a
// notification for an unknown token is dropped, and the server cancels
// with GET/FETCH Observe=1 (RFC 8323 §7.4). go-coap's TCP connection
// ignores WithProcessReceivedMessageFunc, so the response is written here,
// before the handler's deferred actions run (GEN-10).
func (b *Binding) serveTCPMessage(w mux.ResponseWriter, m *mux.Message) {
	cc, ok := w.Conn().(*tcpClient.Conn)
	if !ok {
		return
	}
	oscoreopt.Restore(m.Message)
	if isResponseCode(m.Code()) {
		m.Remove(message.Observe)
	}
	b.serveCoAP(w, m)
	if w.Message().IsModified() {
		if err := cc.Session().WriteMessage(w.Message()); err != nil {
			_ = cc.Close()
		}
		w.Message().SetModified(false)
	}
	b.runAfters(cc)
}
