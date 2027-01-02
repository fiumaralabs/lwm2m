// Package bootstrap implements the LwM2M Bootstrap-Server (Core §6.1,
// Transport §6.4.2): Client-Initiated Bootstrap (Bootstrap-Request, then
// Bootstrap-Delete, -Write, -Discover, -Read and -Finish), Bootstrap-Pack-
// Request, and the server side of Server-Initiated Bootstrap, over
// CoAP/UDP and CoAP/DTLS (PSK, X.509).
package bootstrap

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/fiumaralabs/lwm2m/transport/coap"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/codec"
	_ "github.com/fiumaralabs/lwm2m/codec/all"
	"github.com/fiumaralabs/lwm2m/internal/coapdo"
	"github.com/fiumaralabs/lwm2m/internal/dtlscoap"
	"github.com/fiumaralabs/lwm2m/link"
	"github.com/fiumaralabs/lwm2m/server"
	coapdtls "github.com/plgd-dev/go-coap/v3/dtls"
	dtlsServer "github.com/plgd-dev/go-coap/v3/dtls/server"
	"github.com/plgd-dev/go-coap/v3/message"
	"github.com/plgd-dev/go-coap/v3/message/codes"
	"github.com/plgd-dev/go-coap/v3/message/pool"
	"github.com/plgd-dev/go-coap/v3/mux"
	coapnet "github.com/plgd-dev/go-coap/v3/net"
	"github.com/plgd-dev/go-coap/v3/options"
	"github.com/plgd-dev/go-coap/v3/options/config"
	tcpClient "github.com/plgd-dev/go-coap/v3/tcp/client"
	"github.com/plgd-dev/go-coap/v3/udp"
	"github.com/plgd-dev/go-coap/v3/udp/client"
	udpServer "github.com/plgd-dev/go-coap/v3/udp/server"
)

// ExchangeLifetime is EXCHANGE_LIFETIME (RFC 7252 §4.8.2): a client that
// gets no Bootstrap-Finish within it considers bootstrap failed (BS-08).
const ExchangeLifetime = 247 * time.Second

// Config configures a Server. Zero values select spec defaults.
type Config struct {
	Configs  ConfigStore          // per-endpoint bootstrap configs; default in-memory
	Security server.SecurityStore // credentials for the bootstrap connection; default in-memory
	// OnSession is called when a session ends, from the session goroutine.
	OnSession func(Result)
	// Recorder persists a completed session. RecordError receives persistence failures.
	Recorder    func(Result) error
	RecordError func(error)
	// SessionTimeout bounds a session from Bootstrap-Request to the
	// Finish response. Default ExchangeLifetime (BS-08).
	SessionTimeout time.Duration
	// RequestTimeout bounds one attempt of a downlink request, CoAP
	// retransmissions included. Default 45 s.
	RequestTimeout time.Duration
	// Retries is how often a timed-out request is re-sent as a new message
	// (new MID): Anjay Lite ignores retransmitted bootstrap requests (T49).
	// Default 2; negative disables.
	Retries int
	// DisablePack answers Bootstrap-Pack-Request with 5.01 (BS-12).
	DisablePack bool
	// CorrectFinish is called after a 4.06 Finish and a successful Discover.
	// Return nil to give up, or a configuration of corrective deletes and writes.
	// Sequence and Read are not supported. The callback runs in the session
	// goroutine, must respect ctx, and may be called concurrently for endpoints.
	CorrectFinish func(ctx context.Context, endpoint string, result codes.Code, links []link.Entry) *BootstrapConfig
	// FinishRetries bounds corrective cycles. Zero defaults to one; negative disables.
	FinishRetries int
	// MaxPendingHandshakes is how many unfinished handshakes each DTLS and TLS
	// listener allows. At the limit the oldest is cancelled to admit a new one.
	// Non-positive values select the default of 8192.
	MaxPendingHandshakes int
	// MaxPeers is how many addresses a plain UDP listener keeps a connection
	// for. At the limit an idle one is closed to admit a new one, never one with
	// a request in flight. Non-positive values select the default of 10,000.
	// DTLS listeners are not limited: a completed handshake takes credentials.
	MaxPeers int
}

// Server is an LwM2M Bootstrap-Server.
type Server struct {
	cfg    Config
	router *mux.Router

	mu        sync.Mutex
	sessions  map[string]*session // by endpoint
	oscore    atomic.Pointer[OSCORE]
	udp       []*udpServer.Server
	dtls      []*dtlsServer.Server
	closers   []func() error
	afters    sync.Map // mux.Conn -> func(), started once the response is out
	pendingMu sync.Mutex
	pending   map[responseKey]*pendingResponse
	wg        sync.WaitGroup
	closed    bool
	closeDone chan struct{}
	closeErr  error
}

// New returns a Server. Call Listen* to start serving.
func New(cfg Config) *Server {
	if cfg.Configs == nil {
		cfg.Configs = NewMemoryConfigStore()
	}
	if cfg.Security == nil {
		cfg.Security = server.NewMemorySecurityStore()
	}
	if cfg.SessionTimeout == 0 {
		cfg.SessionTimeout = ExchangeLifetime
	}
	if cfg.RequestTimeout == 0 {
		cfg.RequestTimeout = 45 * time.Second
	}
	if cfg.Retries == 0 {
		cfg.Retries = 2
	}
	s := &Server{cfg: cfg, sessions: map[string]*session{}}
	s.router = mux.NewRouter()
	s.router.DefaultHandle(mux.HandlerFunc(s.serveCoAP))
	return s
}

// Configs returns the config store.
func (s *Server) Configs() ConfigStore { return s.cfg.Configs }

// Security returns the security store.
func (s *Server) Security() server.SecurityStore { return s.cfg.Security }

// ListenUDP serves CoAP over plain UDP (NoSec) on addr.
func (s *Server) ListenUDP(addr string) (net.Addr, error) {
	l, err := coapnet.NewListenUDP("udp", addr)
	if err != nil {
		return nil, err
	}
	srv := udp.NewServer(options.WithMux(s.router), options.WithBlockwise(true, coap.BlockSZX, s.cfg.RequestTimeout),
		options.WithProcessReceivedMessageFunc(s.process), options.WithRequestMonitor(s.capture), options.WithOSCOREProxy(), dtlscoap.MaxPeers(s.cfg.MaxPeers))
	s.mu.Lock()
	s.udp = append(s.udp, srv)
	s.closers = append(s.closers, l.Close)
	s.mu.Unlock()
	go func() { _ = srv.Serve(l) }()
	return l.LocalAddr(), nil
}

// MinPSKKey is the shortest (D)TLS PSK the default PSK lookup accepts:
// PSK suites MUST NOT be used with low-entropy secrets (T §5.2.4, BS-10).
const MinPSKKey = 16

// DTLSConfig configures a DTLS listener, as for the Server
// (coap.DTLSConfig): Options go to pion/dtls after the defaults. PSK
// defaults to a lookup in the security store; X.509 needs Certificates,
// ClientCAs and ClientAuth (coap.Binding.DTLSConfig builds them). RPK
// (RFC 7250) is not supported, because pion/dtls lacks it: a known gap
// against BS-10.
type DTLSConfig = coap.DTLSConfig

// ListenDTLS serves CoAP over DTLS 1.2 and 1.3 on addr. BS-10: the
// listener accepts PSK and certificate clients.
func (s *Server) ListenDTLS(addr string, dc DTLSConfig) (net.Addr, error) {
	psk := func(id []byte) ([]byte, error) {
		si, ok := s.cfg.Security.ByPSKIdentity(string(id))
		if !ok || len(si.PSKKey) == 0 {
			return nil, errors.New("bootstrap: unknown PSK identity")
		}
		if len(si.PSKKey) < MinPSKKey {
			return nil, errors.New("bootstrap: PSK shorter than 128 bits (BS-10: no low-entropy secrets)")
		}
		return si.PSKKey, nil
	}
	l, err := dtlscoap.Listen("udp", addr, dtlscoap.ServerConfig(dc.Options, dc.CIDLen(), dc.SessionTTL, psk))
	if err != nil {
		return nil, err
	}
	srv := coapdtls.NewServer(options.WithMux(s.router), options.WithBlockwise(true, coap.BlockSZX, s.cfg.RequestTimeout),
		options.WithProcessReceivedMessageFunc(s.process), options.WithRequestMonitor(s.capture), options.WithOSCOREProxy(), options.WithMaxConnections(0),
		dtlscoap.MaxPendingHandshakes(s.cfg.MaxPendingHandshakes))
	s.mu.Lock()
	s.dtls = append(s.dtls, srv)
	s.closers = append(s.closers, l.Close)
	s.mu.Unlock()
	go func() { _ = srv.Serve(l) }()
	return l.Addr(), nil
}

// Close stops the listeners and cancels running sessions.
func (s *Server) Close() error {
	s.mu.Lock()
	if s.closed {
		done := s.closeDone
		s.mu.Unlock()
		<-done
		return s.closeErr
	}
	s.closed = true
	s.closeDone = make(chan struct{})
	for _, ss := range s.sessions {
		ss.cancel(ErrCancelled)
	}
	udps, dtlss, closers := s.udp, s.dtls, s.closers
	s.mu.Unlock()
	for _, u := range udps {
		u.Stop()
	}
	for _, d := range dtlss {
		d.Stop()
	}
	var errs []error
	for _, c := range closers {
		if err := c(); err != nil && !errors.Is(err, net.ErrClosed) {
			errs = append(errs, err)
		}
	}
	s.wg.Wait()
	s.closeErr = errors.Join(errs...)
	close(s.closeDone)
	return s.closeErr
}

// --- CoAP binding -------------------------------------------------------

// coapPeer is the server.Peer of one CoAP session: binding U (UDP, DTLS)
// or T (TCP, TLS).
type coapPeer struct {
	cc      mux.Conn
	binding string
	server  *Server
}

type responseKey struct {
	conn  mux.Conn
	token string
}

type pendingResponse struct {
	ready chan struct{}
	value *server.Message
}

func (p coapPeer) Identity() server.Identity {
	return coap.IdentityOf(p.cc.NetConn(), p.cc.RemoteAddr())
}
func (p coapPeer) RemoteAddr() net.Addr { return p.cc.RemoteAddr() }
func (p coapPeer) Binding() string      { return p.binding }

// Exchange sends one CON request (GEN-03); each call is a new message ID.
func (p coapPeer) Exchange(ctx context.Context, req *server.Message) (*server.Message, error) {
	m := p.cc.AcquireMessage(ctx)
	// Not released to the pool: go-coap's block-wise cache can still read a sent message after Do/WriteMessage returns (data race on Reset).
	m.SetCode(req.Code)
	m.SetType(message.Confirmable)
	if err := m.SetPath(req.Path); err != nil {
		return nil, err
	}
	tok, err := message.GetToken()
	if err != nil {
		return nil, err
	}
	m.SetToken(tok)
	if req.Accept != nil {
		m.SetAccept(message.MediaType(*req.Accept))
	}
	if req.Format != nil {
		m.SetContentFormat(message.MediaType(*req.Format))
	}
	if req.Payload != nil {
		m.SetBody(bytes.NewReader(req.Payload))
	}
	key := responseKey{p.cc, string(tok)}
	slot := &pendingResponse{ready: make(chan struct{})}
	p.server.pendingMu.Lock()
	if p.server.pending == nil {
		p.server.pending = make(map[responseKey]*pendingResponse)
	}
	p.server.pending[key] = slot
	p.server.pendingMu.Unlock()
	defer func() {
		p.server.pendingMu.Lock()
		delete(p.server.pending, key)
		p.server.pendingMu.Unlock()
	}()
	res, err := coapdo.Do(p.cc, m)
	if err != nil {
		// A queued response may reach our hook just after connection closure.
		// Bound the wait and never turn a missing response into success.
		if p.cc.Context().Err() != nil && ctx.Err() == nil {
			timer := time.NewTimer(100 * time.Millisecond)
			select {
			case <-slot.ready:
			case <-ctx.Done():
			case <-timer.C:
			}
			timer.Stop()
		}
		p.server.pendingMu.Lock()
		captured := slot.value
		p.server.pendingMu.Unlock()
		if captured != nil {
			return captured, nil
		}
		return nil, err
	}
	defer p.cc.ReleaseMessage(res)
	return coap.FromPool(res)
}

func (s *Server) serveCoAP(w mux.ResponseWriter, m *mux.Message) {
	cc := w.Conn()
	peer := coapPeer{cc: cc, binding: "U", server: s}
	if _, tcp := cc.(*tcpClient.Conn); tcp {
		peer.binding = "T"
	}
	if o := s.oscore.Load(); o != nil && s.interceptOSCORE(o, w, m, peer) {
		return // OSCORE layer (T §5.4.3)
	}
	msg, err := coap.FromPool(m.Message)
	if err != nil {
		return
	}
	resp, after := s.HandleUplink(peer, msg)
	s.afters.Store(cc, after)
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
}

// beginWork prevents wait-group additions after Close starts waiting.
func (s *Server) beginWork() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false
	}
	s.wg.Add(1)
	return true
}

// process runs the handler, then starts what it deferred, so the session's
// first request follows the 2.04 to Bootstrap-Request.
func (s *Server) process(req *pool.Message, cc *client.Conn, handler config.HandlerFunc[*client.Conn]) {
	if !s.beginWork() {
		return
	}
	defer s.wg.Done()
	cc.ProcessReceivedMessageWithHandler(req, handler)
	if f, ok := s.afters.LoadAndDelete(cc); ok {
		f.(func())()
	}
}

// capture keeps a copy of the response to a pending request. It runs on the
// connection's read path: since v3.9 go-coap discards the messages it has
// queued when the client closes the connection right after its response.
func (s *Server) capture(cc *client.Conn, req *pool.Message) (drop bool, err error) {
	// Raw block-wise fragments are not complete responses and must be left
	// to go-coap's reassembly instead of being returned on connection failure.
	if req.Code() >= 64 && req.Code() < 192 && req.Type() != message.Reset &&
		!req.Options().HasOption(message.Block1) && !req.Options().HasOption(message.Block2) {
		key := responseKey{cc, string(req.Token())}
		s.pendingMu.Lock()
		if slot := s.pending[key]; slot != nil && slot.value == nil {
			body := req.Body()
			var pos int64
			var err error
			if body != nil {
				pos, err = body.Seek(0, io.SeekCurrent)
			}
			var captured *server.Message
			if err == nil {
				captured, err = coap.FromPool(req)
				if body != nil {
					_, seekErr := body.Seek(pos, io.SeekStart)
					err = errors.Join(err, seekErr)
				}
			}
			if err == nil {
				slot.value = captured
				close(slot.ready)
			}
		}
		s.pendingMu.Unlock()
	}
	return false, nil
}

// StartServerInitiated starts a bootstrap session without a Bootstrap-Request.
// The caller must supply a live peer for the endpoint and ensure the client
// accepts server-initiated bootstrap. The peer identity is checked against the
// configured security store. An endpoint with an OSCORE context needs a peer
// whose identity is ModeOSCORE: one with a (D)TLS identity is refused, as it
// does not show whether OSCORE protects it too.
// Completion is reported through OnSession and Recorder.
// A new session replaces any existing session for the endpoint.
func (s *Server) StartServerInitiated(peer server.Peer, endpoint string) error {
	if peer == nil || endpoint == "" {
		return errors.New("bootstrap: peer and endpoint are required")
	}
	id := peer.Identity()
	ep, cfg, ok, err := s.endpoint(id, endpoint, id.Mode == server.ModeOSCORE)
	if errors.Is(err, errOSCORERequired) {
		return err
	}
	if err != nil {
		return fmt.Errorf("bootstrap: lookup endpoint: %w", err)
	}
	if !ok {
		return errors.New("bootstrap: unknown or unauthorized endpoint")
	}
	if err := cfg.Validate(); err != nil {
		return fmt.Errorf("bootstrap: invalid configuration: %w", err)
	}
	format := lwm2m.FormatTLV
	if cfg.ContentFormat != nil {
		format = *cfg.ContentFormat
	}
	ss := s.newSession(ep, id, tokenPeer{peer}, cfg, format, nil)
	if ss == nil {
		return errors.New("bootstrap: server closed")
	}
	go ss.run()
	return nil
}

// tokenPeer supplies the request token expected by server transport peers.
type tokenPeer struct{ server.Peer }

func (p tokenPeer) Exchange(ctx context.Context, req *server.Message) (*server.Message, error) {
	token, err := message.GetToken()
	if err != nil {
		return nil, err
	}
	copy := *req
	copy.Token = token
	return p.Peer.Exchange(ctx, &copy)
}

// --- uplink -------------------------------------------------------------

func status(c codes.Code) *server.Message { return &server.Message{Code: c} }

func noop() {}

// HandleUplink processes a request the client sent on peer:
// Bootstrap-Request (POST /bs) or Bootstrap-Pack-Request (GET /bspack).
// It returns the response and a function the binding must call once the
// response is sent; it starts the bootstrap session. The request arrived
// without OSCORE, so one for an endpoint with an OSCORE context gets 4.01; use
// OSCORE.HandleUplink for a verified request.
func (s *Server) HandleUplink(peer server.Peer, m *server.Message) (resp *server.Message, after func()) {
	return s.handleUplink(peer, m, false)
}

func (s *Server) handleUplink(peer server.Peer, m *server.Message, protected bool) (resp *server.Message, after func()) {
	switch m.Path {
	case "/bs":
		if m.Code != codes.POST {
			return status(codes.MethodNotAllowed), noop
		}
		return s.bootstrapRequest(peer, m, protected)
	case "/bspack":
		if s.cfg.DisablePack {
			return status(codes.NotImplemented), noop // BS-12
		}
		if m.Code != codes.GET {
			return status(codes.MethodNotAllowed), noop
		}
		return s.packRequest(peer, m, protected), noop
	}
	return status(codes.NotFound), noop
}

func queryParams(qs []string) map[string]string {
	out := map[string]string{}
	for _, q := range qs {
		k, v, _ := strings.Cut(q, "=")
		if _, dup := out[k]; !dup {
			out[k] = v
		}
	}
	return out
}

var errOSCORERequired = errors.New("bootstrap: the endpoint has an OSCORE context and must use OSCORE")

// endpointFailure is the answer to an error of Server.endpoint.
func endpointFailure(err error) codes.Code {
	if errors.Is(err, errOSCORERequired) {
		return codes.Unauthorized // T Tbl 6.7-2
	}
	return codes.InternalServerError
}

// endpoint resolves and authorises the endpoint of a Bootstrap-Request or
// -Pack-Request. ok=false means 4.00: no ep and none derivable (BS-20),
// ep not bound to the authenticated identity (BS-01, SEC-06, C1), a NoSec
// request for an endpoint that has credentials (SEC-07), or no config. An
// error means that a store failed: it does not mean "no credentials". The
// exception is errOSCORERequired, for a request without OSCORE (protected is
// false) for an endpoint that has an OSCORE context.
func (s *Server) endpoint(id server.Identity, ep string, protected bool) (string, *BootstrapConfig, bool, error) {
	security := server.CheckedSecurity(s.cfg.Security)
	if ep == "" {
		switch id.Mode {
		case server.ModePSK:
			si, ok, err := security.ByPSKIdentityChecked(id.PSKIdentity)
			if err != nil {
				return "", nil, false, err
			}
			if ok {
				ep = si.Endpoint
			}
		case server.ModeX509:
			ep = id.CertCN
		}
		if ep == "" {
			return "", nil, false, nil
		}
	}
	if o := s.oscore.Load(); o != nil && !protected && o.Bound(ep) {
		return "", nil, false, errOSCORERequired
	}
	si, has, err := security.ByEndpointChecked(ep)
	if err != nil {
		return "", nil, false, err
	}
	if id.Mode == server.ModeOSCORE {
		if has || id.OSCOREEndpoint == "" || id.OSCOREEndpoint != ep {
			return "", nil, false, nil
		}
	} else if id.Secure() != has || has && !si.Matches(id) {
		return "", nil, false, nil
	}
	if configs, ok := s.cfg.Configs.(ErrorConfigStore); ok {
		c, found, err := configs.GetWithError(ep)
		return ep, c, found, err
	}
	c, ok := s.cfg.Configs.Get(ep)
	return ep, c, ok, nil
}

func (s *Server) bootstrapRequest(peer server.Peer, m *server.Message, protected bool) (*server.Message, func()) {
	q := queryParams(m.Query)
	id := peer.Identity()
	ep, cfg, ok, err := s.endpoint(id, q["ep"], protected)
	if err != nil {
		return status(endpointFailure(err)), noop
	}
	if !ok {
		return status(codes.BadRequest), noop
	}
	if err := cfg.Validate(); err != nil {
		return status(codes.InternalServerError), noop
	}
	// BS-02: pct is the client's preferred format; one we cannot write
	// with is 4.15 (BS-01). Without pct: the config's, else TLV.
	format := lwm2m.FormatTLV
	if v, has := q["pct"]; has {
		n, err := strconv.ParseUint(v, 10, 16)
		if err != nil {
			return status(codes.BadRequest), noop
		}
		if !multiFormat(lwm2m.ContentFormat(n)) {
			return status(codes.UnsupportedMediaType), noop
		}
		format = lwm2m.ContentFormat(n)
	}
	if cfg.ContentFormat != nil {
		format = *cfg.ContentFormat
	}
	ss := s.newSession(ep, id, peer, cfg, format, m.Query)
	if ss == nil {
		return status(codes.ServiceUnavailable), noop // closing
	}
	return status(codes.Changed), func() { go ss.run() }
}

// packFormat picks the Bootstrap-Pack format from Accept (BS-12).
func packFormat(accept *lwm2m.ContentFormat) (lwm2m.ContentFormat, bool) {
	if accept == nil {
		return lwm2m.FormatSenMLCBOR, true // what Anjay asks for (T58)
	}
	switch f := accept.Canonical(); f {
	case lwm2m.FormatSenMLCBOR, lwm2m.FormatSenMLJSON, lwm2m.FormatLwM2MCBOR:
		return f, true
	}
	return 0, false
}

// parseAcc reads acc (BS-14): BS-account instances in CoRE link format,
// instance paths without parameters, of /0, /21, /23 or /24.
func parseAcc(v string) (sec, osc []uint16, err error) {
	links, err := link.Parse(v)
	if err != nil {
		return nil, nil, err
	}
	for _, l := range links {
		p, err := lwm2m.ParsePath(l.URI)
		if err != nil || !p.IsInstance() || len(l.Params) > 0 {
			return nil, nil, fmt.Errorf("bootstrap: acc link %q", l.URI)
		}
		switch p.Object() {
		case 0:
			sec = append(sec, p.Instance())
		case 21:
			osc = append(osc, p.Instance())
		case 23, 24:
		default:
			return nil, nil, fmt.Errorf("bootstrap: acc link %q is not a BS-account object", l.URI)
		}
	}
	return sec, osc, nil
}

// packRequest answers Bootstrap-Pack-Request (C §6.1.7.7, BS-12, BS-15).
func (s *Server) packRequest(peer server.Peer, m *server.Message, protected bool) *server.Message {
	if !s.beginWork() {
		return status(codes.ServiceUnavailable)
	}
	defer s.wg.Done()
	q := queryParams(m.Query)
	id := peer.Identity()
	ep, cfg, ok, err := s.endpoint(id, q["ep"], protected)
	if err != nil {
		return status(endpointFailure(err))
	}
	if !ok {
		return status(codes.BadRequest)
	}
	if err := cfg.Validate(); err != nil {
		return status(codes.InternalServerError)
	}
	format, ok := packFormat(m.Accept)
	if !ok {
		return status(codes.NotAcceptable)
	}
	bsIDs, oscIDs, err := parseAcc(q["acc"])
	if err != nil {
		return status(codes.BadRequest)
	}
	_, writes := cfg.plan(bsIDs, true) // packable checks the Pack covers the deletes
	res := Result{Endpoint: ep, Identity: id, Pack: true, Format: format, Query: m.Query, StartedAt: time.Now().UTC()}
	why := cfg.packable(writes)
	// AutoIDForSecurityObject promises that no /0 write lands on the client's
	// BS account. A Pack has no Bootstrap-Discover, so only acc (BS-14, 1.2.1)
	// names that instance; pre-1.2.1 clients (Anjay 3.15) omit it. Refuse
	// (4.05, BS-12) so the client falls back to Bootstrap-Request, whose
	// Discover finds the account (found by interop/peers with Anjay: a Pack
	// /0/1 replaced its BS account at /0/1).
	if _, hasAcc := q["acc"]; why == "" && cfg.AutoIDForSecurityObject && !hasAcc {
		why = "no acc: AutoIDForSecurityObject cannot locate the BS account"
	}
	// The client keeps its BS account's /21 instance (BS-15): a Pack
	// instance on that ID would clash with it.
	// ponytail: refused, so the client falls back to Bootstrap-Request;
	// renumber /21 and rewrite /0/x/17 if a deployment needs the Pack.
	for _, w := range writes {
		if w.Path.Object() == 21 && w.Path.Len() >= 2 && slices.Contains(oscIDs, w.Path.Instance()) {
			why = "/21/" + strconv.Itoa(int(w.Path.Instance())) + " is the client's BS-account OSCORE instance (acc)"
		}
	}
	if why != "" {
		res.Err = fmt.Errorf("%w: %s", ErrPackRefused, why)
		s.report(res)
		return status(codes.MethodNotAllowed) // supported but refused (BS-12)
	}
	var nodes []lwm2m.Node
	for _, w := range writes {
		nodes = append(nodes, w.Nodes...)
	}
	lwm2m.SortNodes(nodes)
	cd, err := codec.For(format)
	if err != nil {
		return status(codes.InternalServerError)
	}
	body, err := cd.Encode(lwm2m.Root, nodes)
	if err != nil {
		res.Err = err
		s.report(res)
		return status(codes.InternalServerError)
	}
	// A Pack supersedes a classic session still running for ep.
	s.mu.Lock()
	if old := s.sessions[ep]; old != nil {
		old.cancel(ErrCancelled)
		delete(s.sessions, ep)
	}
	s.mu.Unlock()
	s.report(res)
	return &server.Message{Code: codes.Content, Format: &format, Payload: body}
}

func (s *Server) report(r Result) {
	r.EndedAt = time.Now().UTC()
	if s.cfg.Recorder != nil {
		if err := s.cfg.Recorder(r); err != nil && s.cfg.RecordError != nil {
			s.cfg.RecordError(err)
		}
	}
	if s.cfg.OnSession != nil {
		s.cfg.OnSession(r)
	}
}
