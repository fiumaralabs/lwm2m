package coap

import (
	"bytes"
	"container/list"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/fiumaralabs/lwm2m/security/oscore"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/plgd-dev/go-coap/v3/message"
	"github.com/plgd-dev/go-coap/v3/message/codes"
	"github.com/plgd-dev/go-coap/v3/message/pool"
	"github.com/plgd-dev/go-coap/v3/mux"
	"github.com/plgd-dev/go-coap/v3/udp/client"
)

// OSCORE is the server's OSCORE layer (T §5.4, RFC 8613) over the CoAP
// bindings. It verifies protected requests from clients, protects the
// responses, protects Device Management requests to clients (the Server is
// then the OSCORE client, OSC-06) and verifies their responses and
// notifications. It sits in serveCoAP, under the LwM2M core, so a request
// reaches HandleUplink only after OSCORE verified it.
//
// Freshness (OSC-04, RFC 8613 Appendix B.1.2, RFC 9175): the first request
// on a context after it was added, or after a server restart, is answered
// with a protected 4.01 carrying an Echo option; only the repeated request
// with that Echo is processed, and its Partial IV becomes the lower limit
// of the replay window. A Register is always the first request of a new
// context, so it always goes through Echo.
type OSCORE struct {
	*oscore.Responder // contexts, Echo freshness, Appendix B.2 (shared with the Bootstrap-Server)
	b                 *Binding
	// Lookup finds a persisted context by recipient ID or endpoint. Set before serving.
	// An error means the binding is unknown and plain traffic must be refused.
	Lookup func(kid []byte, endpoint string) (string, oscore.Params, bool, error)
	// CredentialSnapshot optionally fences downlink acceptance against the
	// committed credential generation. Set it before serving; nil disables
	// generation checks. The callback must return an atomic, tenant-bound snapshot.
	CredentialSnapshot func(endpoint string) (oscore.Params, [16]byte, bool, error)
	generations        map[*oscore.Entry][16]byte // protected by peerMu
	commitBarrier      sync.RWMutex

	mu               sync.Mutex
	obs              map[string]*oscoreObs // token of an Observe registration
	obsQueue         list.List             // round-robin cleanup, protected by mu
	knownObservation func([]byte) bool
	peers            sync.Map                 // oscorePeerKey -> *oscorePeer
	peerMu           sync.Mutex               // serializes context changes and peer insertion; never held during a store call
	loads            map[*oscoreLoad]struct{} // protected by peerMu
}

// Lock and Unlock implement store.CredentialCommitBarrier. Configure the
// same OSCORE instance on the credential writer before serving. Callbacks
// invoked during notification delivery must not synchronously commit credentials.
// Acceptance of notifications and responses is fenced, but callers may process
// an accepted response after a later credential commit.
func (o *OSCORE) Lock()   { o.commitBarrier.Lock() }
func (o *OSCORE) Unlock() { o.commitBarrier.Unlock() }

type oscoreObs struct {
	e     *oscore.Entry
	x     *oscore.Exchange
	queue *list.Element
}

// OSCOREIdentity identifies a peer by the server context's ID Context and
// Recipient ID (the client's Sender ID). The caller sets the bound endpoint.
func OSCOREIdentity(p oscore.Params) server.Identity {
	return server.Identity{Mode: server.ModeOSCORE, OSCOREIDContext: bytes.Clone(p.IDContext), OSCORESenderID: bytes.Clone(p.RecipientID)}
}

// EnableOSCORE turns the OSCORE layer on and returns it. Calling it again
// returns the same layer.
func (b *Binding) EnableOSCORE() *OSCORE {
	o := &OSCORE{Responder: &oscore.Responder{EchoLifetime: time.Minute, Now: b.srv.Config().Now}, b: b, obs: map[string]*oscoreObs{}, knownObservation: b.srv.KnownObservation}
	if !b.oscore.CompareAndSwap(nil, o) {
		return b.oscore.Load()
	}
	b.srv.AddOSCORELookup(o.bound) // for the other bindings of the server
	return o
}

// ErrOSCOREContextRevoked indicates that the response's security context is no longer current.
var ErrOSCOREContextRevoked = fmt.Errorf("coap: OSCORE: context revoked")

// ErrDuplicateOSCORERecipient is returned when another endpoint already
// uses the same Recipient ID and ID Context (RFC 8613 §3.3).
var ErrDuplicateOSCORERecipient = oscore.ErrDuplicateRecipient

// Put adds or replaces the OSCORE context of endpoint ep. p is the server's
// view: its Sender ID is the client's Recipient ID (/21/x/2) and its
// Recipient ID the client's Sender ID (/21/x/1); use Params.Reverse on the
// client's /21 values. An empty ep binds the endpoint name to the client's
// Sender ID ("ep authenticated by Sender ID", OSC-05); otherwise the
// Register ep must equal ep.
func (o *OSCORE) Put(ep string, p oscore.Params) error {
	if ep == "" {
		ep = string(p.RecipientID)
	}
	l := o.startLoad()
	defer o.endLoad(l)
	for {
		c, gen, err := o.prepare(ep, p)
		if done, err := o.install(l, ep, p, c, gen, true, err); done {
			return err
		}
	}
}

// oscoreLoad is a credential on its way from the store to a context. Store
// calls run without peerMu, so that a slow one delays only its own device.
// changed has the endpoints whose context was set or removed meanwhile: what
// was read for them can be revoked. It is protected by peerMu.
type oscoreLoad struct{ changed map[string]bool }

func (o *OSCORE) startLoad() *oscoreLoad {
	l := &oscoreLoad{}
	o.peerMu.Lock()
	defer o.peerMu.Unlock()
	if o.loads == nil {
		o.loads = make(map[*oscoreLoad]struct{})
	}
	o.loads[l] = struct{}{}
	return l
}

func (o *OSCORE) endLoad(l *oscoreLoad) {
	o.peerMu.Lock()
	defer o.peerMu.Unlock()
	delete(o.loads, l)
}

// changedLocked tells the loads in progress about a change of ep's context.
func (o *OSCORE) changedLocked(ep string) {
	for l := range o.loads {
		if l.changed == nil {
			l.changed = make(map[string]bool)
		}
		l.changed[ep] = true
	}
}

// prepare derives the context of ep, and returns the generation of the exact
// persisted inputs. It calls the store and must not run with peerMu held.
func (o *OSCORE) prepare(ep string, p oscore.Params) (*oscore.Context, [16]byte, error) {
	var gen [16]byte
	if o.CredentialSnapshot != nil {
		stored, g, ok, err := o.CredentialSnapshot(ep)
		if err != nil || !ok {
			return nil, gen, fmt.Errorf("coap: OSCORE credential unavailable")
		}
		// Sequence persistence is local configuration, not key material.
		given := p
		stored.SequenceStore, given.SequenceStore = nil, nil
		if !reflect.DeepEqual(stored, given) {
			return nil, gen, fmt.Errorf("coap: OSCORE credential mismatch")
		}
		gen = g
	}
	c, err := oscore.New(p)
	return c, gen, err
}

// install puts a prepared context in place, or returns why it was not prepared.
// It reports false if the context of ep changed since l read the credential,
// which must then be read again. Without replace it keeps a context that is
// there already.
func (o *OSCORE) install(l *oscoreLoad, ep string, p oscore.Params, c *oscore.Context, gen [16]byte, replace bool, err error) (bool, error) {
	o.peerMu.Lock()
	defer o.peerMu.Unlock()
	old, exists := o.Get(ep)
	if exists && !replace {
		return true, nil
	}
	if l.changed[ep] {
		l.changed = nil
		return false, nil
	}
	if err != nil {
		return true, err
	}
	if err := o.PutContext(ep, p, c); err != nil {
		return true, err
	}
	if o.CredentialSnapshot != nil {
		if o.generations == nil {
			o.generations = make(map[*oscore.Entry][16]byte)
		}
		e, _ := o.Get(ep)
		o.generations[e] = gen
	}
	o.dropPeers(old)
	o.changedLocked(ep)
	return true, nil
}

// current reports whether e is still the context of its endpoint and, with
// CredentialSnapshot, still has the committed credential. It calls the store
// and must not run with peerMu held.
func (o *OSCORE) current(e *oscore.Entry) bool {
	ok, err := o.currentChecked(e)
	return ok && err == nil
}

// currentChecked is current with store failures reported.
func (o *OSCORE) currentChecked(e *oscore.Entry) (bool, error) {
	if current, ok := o.Get(e.Name); !ok || current != e {
		return false, nil
	}
	if o.CredentialSnapshot == nil {
		return true, nil
	}
	_, now, exists, err := o.CredentialSnapshot(e.Name)
	if err != nil {
		return false, fmt.Errorf("oscore credential: %w: %w", server.ErrRegistrationUnavailable, err)
	}
	o.peerMu.Lock()
	defer o.peerMu.Unlock()
	current, ok := o.Get(e.Name)
	gen, tracked := o.generations[e]
	return ok && current == e && tracked && exists && gen == now, nil
}

// discard removes the outdated context e, so that the next message loads the
// stored credential. Without Lookup nothing could load it, and the endpoint
// would look like one without OSCORE.
func (o *OSCORE) discard(e *oscore.Entry) {
	o.peerMu.Lock()
	defer o.peerMu.Unlock()
	if current, ok := o.Get(e.Name); ok && current == e && o.Lookup != nil {
		o.Responder.Remove(e.Name)
		o.changedLocked(e.Name)
		o.dropPeers(e)
	}
}

// CheckPlain is server.CredentialPeer.CheckCredential for messages without
// OSCORE: it refuses them if ep has an OSCORE credential.
func (o *OSCORE) CheckPlain(ep string) error {
	bound, err := o.bound(ep)
	switch {
	case errors.Is(err, server.ErrRegistrationUnavailable):
		return err
	case bound || err != nil:
		return server.ErrPeerRevoked
	}
	return nil
}

// Remove deletes the context of ep and its cached peers. A lookup in progress
// reads the credential again.
func (o *OSCORE) Remove(ep string) bool {
	o.peerMu.Lock()
	defer o.peerMu.Unlock()
	old, _ := o.Get(ep)
	removed := o.Responder.Remove(ep)
	o.changedLocked(ep)
	if removed {
		o.dropPeers(old)
	}
	return removed
}

func (o *OSCORE) dropPeers(old *oscore.Entry) {
	if old == nil {
		return
	}
	delete(o.generations, old)
	o.peers.Range(func(key, _ any) bool {
		if key.(oscorePeerKey).e == old {
			o.peers.Delete(key)
		}
		return true
	})
}

// Context returns the security context of ep.
func (o *OSCORE) Context(ep string) (*oscore.Context, bool) {
	e, ok := o.Get(ep)
	if !ok {
		return nil, false
	}
	return e.Context(), true
}

// bound reports whether ep has an OSCORE credential. It goes by what load read,
// not by a second Get: Remove can drop the context in between, while the
// credential is being replaced.
func (o *OSCORE) bound(ep string) (bool, error) {
	if _, ok := o.Get(ep); ok {
		return true, nil
	}
	return o.load(nil, ep)
}

// load installs the context of a stored credential and reports whether there
// is such a credential, also when its context cannot be installed.
func (o *OSCORE) load(kid []byte, endpoint string) (bool, error) {
	if o.Lookup == nil {
		return false, nil
	}
	l := o.startLoad()
	defer o.endLoad(l)
	for {
		name, p, ok, err := o.Lookup(kid, endpoint)
		if err != nil {
			return false, fmt.Errorf("oscore lookup: %w: %w", server.ErrRegistrationUnavailable, err)
		}
		if !ok {
			return false, nil
		}
		if _, exists := o.Get(name); exists {
			return true, nil
		}
		c, gen, err := o.prepare(name, p)
		if done, err := o.install(l, name, p, c, gen, false, err); done {
			return true, err
		}
	}
}

// intercept handles a message carrying the OSCORE option, and refuses
// unprotected requests that try to act for an OSCORE endpoint. false hands
// the message to the normal path.
func (o *OSCORE) intercept(w mux.ResponseWriter, m *mux.Message, cc mux.Conn) bool {
	if !m.HasOption(oscore.OptionOSCORE) {
		return o.guardPlain(w, m)
	}
	in, err := PoolToMessage(m.Message)
	if err != nil {
		return true
	}
	peerOf := func(e *oscore.Entry) *oscorePeer { return o.peer(cc, e) }
	if isResponseCode(m.Code()) {
		_, durable := cc.(*client.Conn)
		after, err := o.notification(in, peerOf, durable)
		if err != nil {
			panic(abortNotification{})
		}
		o.b.defer_(cc, after)
		return true
	}
	out, after := o.serve(in, peerOf)
	o.b.defer_(cc, after)
	WriteCoAP(w, out)
	return true
}

// CoAPWire is a binding that moves whole CoAP messages outside go-coap,
// e.g. SMS (T §5.3.1: SMS NoSec plus /0/x/17 = SMS protected by OSCORE).
// Its Peer methods describe the transport session; ExchangeCoAP sends one
// request, options included, and returns the response as received.
type CoAPWire interface {
	server.Peer
	ExchangeCoAP(ctx context.Context, req message.Message) (message.Message, error)
}

// HandleCoAP is the OSCORE layer for a CoAPWire binding, as for UDP: a
// protected request is verified (Echo freshness on first use, OSC-04),
// served by the core with a Peer whose downlinks are protected, and reply
// is the protected response; a protected notification is verified and
// delivered (reply nil); an unprotected Register, Update or De-register
// for an OSCORE endpoint gets an unprotected 4.01, and an unprotected
// notification for an OSCORE observation is dropped. handled false: an
// unprotected message OSCORE does not concern, for the binding's normal
// path. The binding sends reply, then calls after (never nil).
func (o *OSCORE) HandleCoAP(w CoAPWire, in message.Message) (reply *message.Message, after func(), handled bool) {
	peerOf := func(e *oscore.Entry) *oscorePeer { return o.wirePeer(w, e) }
	resp := isResponseCode(in.Code)
	switch {
	case in.Options.HasOption(oscore.OptionOSCORE):
	default:
		refusal := o.guard(resp, in.Token, in.Options)
		if refusal == 0 {
			return nil, func() {}, false
		}
		if resp {
			return nil, func() {}, true
		}
		m := oscore.PlainError(refusal, "")
		return &m, func() {}, true
	}
	if resp {
		after, _ := o.notification(in, peerOf, false)
		return nil, after, true
	}
	out, after := o.serve(in, peerOf)
	return &out, after, true
}

// guardPlain answers 4.01 to an unprotected Register, Update or
// De-register for an endpoint that has an OSCORE context, and drops
// unprotected notifications for OSCORE observations (see guard).
func (o *OSCORE) guardPlain(w mux.ResponseWriter, m *mux.Message) bool {
	resp := isResponseCode(m.Code())
	refusal := o.guard(resp, m.Token(), m.Options())
	if refusal == 0 {
		return false
	}
	if !resp {
		plainError(w, refusal, "")
	}
	return true
}

// guard reports an unprotected message to refuse: a Register, Update or
// De-register for an endpoint that has an OSCORE context, or a
// notification for an OSCORE observation. Such a client must use OSCORE
// (OSC-08), so the plain message is not from it (T Tbl 6.7-2). The core refuses
// the rest with CheckCredential: a Send, and a Register without ep. It returns 0 to
// let the message through, 4.01 to refuse it, or 5.03 when the stores cannot
// tell, so a client without OSCORE retries.
func (o *OSCORE) guard(resp bool, token []byte, opts message.Options) codes.Code {
	if resp {
		o.mu.Lock()
		_, protected := o.obs[string(token)]
		o.mu.Unlock()
		if protected {
			return codes.Unauthorized
		}
		return 0
	}
	p, _ := opts.Path()
	seg := strings.Split(strings.Trim(p, "/"), "/")
	ep := ""
	switch {
	case len(seg) == 1 && seg[0] == "rd":
		qs, _ := opts.Queries()
		for _, q := range qs {
			if v, ok := strings.CutPrefix(q, "ep="); ok {
				ep = v
			}
		}
	case len(seg) == 2 && seg[0] == "rd":
		reg, ok, err := server.Checked(o.b.srv.Store()).ByIDChecked(seg[1])
		if err != nil {
			return codes.ServiceUnavailable
		}
		if ok {
			ep = reg.Endpoint
		}
	}
	if ep == "" {
		return 0
	}
	switch err := o.CheckPlain(ep); {
	case errors.Is(err, server.ErrRegistrationUnavailable):
		return codes.ServiceUnavailable
	case err != nil:
		return codes.Unauthorized
	}
	return 0
}

// plainError sends an unprotected OSCORE error (RFC 8613 §8.2).
func plainError(w mux.ResponseWriter, code codes.Code, diag string) {
	WriteCoAP(w, oscore.PlainError(code, diag))
}

// WriteCoAP sends m as the response, its options replacing go-coap's.
func WriteCoAP(w mux.ResponseWriter, m message.Message) {
	var body io.ReadSeeker
	if len(m.Payload) > 0 {
		body = bytes.NewReader(m.Payload)
	}
	_ = w.SetResponse(m.Code, message.TextPlain, body)
	w.Message().ResetOptionsTo(m.Options)
}

// serve verifies an OSCORE request (RFC 8613 §8.2) with freshness
// (OSC-04), applies the endpoint binding, runs it through the LwM2M core
// with the peer of its context and returns the protected response (§8.3)
// and the core's after.
func (o *OSCORE) serve(in message.Message, peerOf func(*oscore.Entry) *oscorePeer) (message.Message, func()) {
	nop := func() {}
	if v, err := in.Options.GetBytes(oscore.OptionOSCORE); err == nil {
		if h, err := oscore.ParseHeader(v); err == nil && h.KID != nil && !o.HasRecipient(h.KID) {
			if _, err := o.load(h.KID, ""); errors.Is(err, server.ErrRegistrationUnavailable) {
				return oscore.PlainError(codes.ServiceUnavailable, ""), nop
			} else if err != nil {
				return oscore.PlainError(codes.Unauthorized, ""), nop
			}
		}
	}
	q, reply := o.Verify(in)
	if q == nil {
		return reply, nop
	}
	msg, err := MessageFromCoAP(q.Inner)
	if err != nil {
		return oscore.PlainError(codes.BadRequest, ""), nop
	}
	// The transport header is outside OSCORE encryption.
	if message.ValidateMID(in.MessageID) {
		mid := uint16(in.MessageID)
		msg.MessageID = &mid
	}
	peer := peerOf(q.Entry)
	if code := o.bind(msg, q.Entry, peer); code != 0 {
		return protect(q, message.Message{Code: code}), nop
	}
	resp, after := o.b.srv.HandleUplink(peer, msg)
	if resp == nil {
		resp = &server.Message{Code: codes.Changed}
	}
	return protect(q, toCoAPMessage(resp)), after
}

// bind enforces the endpoint ↔ Sender ID binding (OSC-05, SEC-15): a
// Register's ep must be the context's endpoint (4.00 otherwise) and is
// filled in when omitted; requests on a registration must come from the
// context that registered it.
func (o *OSCORE) bind(msg *server.Message, e *oscore.Entry, peer server.Peer) codes.Code {
	seg := segments(msg)
	switch {
	case len(seg) == 1 && seg[0] == "rd" && msg.Code == codes.POST:
		found := false
		for _, q := range msg.Query {
			if v, ok := strings.CutPrefix(q, "ep="); ok {
				if v != e.Name {
					return codes.BadRequest
				}
				found = true
			}
		}
		if !found {
			msg.Query = append(msg.Query, "ep="+e.Name)
		}
	case len(seg) == 2 && seg[0] == "rd":
		if reg, ok := o.b.srv.Store().ByID(seg[1]); ok && !reg.Identity.Equal(peer.Identity()) {
			return codes.BadRequest
		}
	}
	return 0
}

func protect(q *oscore.Request, rm message.Message) message.Message {
	prot, err := q.Protect(rm)
	if err != nil {
		return oscore.PlainError(codes.InternalServerError, "")
	}
	return prot
}

// notification verifies a protected notification (RFC 8613 §8.4, §7.4.1)
// and hands it to the core. A notification that fails verification is
// dropped; it does not cancel the observation (§8.4.2). It returns the
// core's after.
func (o *OSCORE) notification(in message.Message, peerOf func(*oscore.Entry) *oscorePeer, durable bool) (func(), error) {
	o.commitBarrier.RLock()
	defer o.commitBarrier.RUnlock()
	nop := func() {}
	tok := string(in.Token)
	o.mu.Lock()
	b := o.obs[tok]
	o.mu.Unlock()
	if b == nil {
		return nop, nil
	}
	if !o.b.srv.KnownObservation(in.Token) {
		o.mu.Lock()
		o.forgetObservation(tok, b)
		o.mu.Unlock()
		return nop, nil
	}
	after := nop
	var acceptErr error
	_, err := b.e.Context().UnprotectResponseWith(in, b.x, func(inner message.Message) error {
		if !o.current(b.e) {
			o.b.srv.ForgetObservation(in.Token)
			o.mu.Lock()
			o.forgetObservation(tok, b)
			o.mu.Unlock()
			return nil
		}
		msg, err := MessageFromCoAP(inner)
		if err != nil {
			return nil
		}
		if durable && msg.Observe != nil {
			acceptErr = o.b.srv.AcceptNotification(peerOf(b.e), msg)
			return acceptErr
		}
		_, after = o.b.srv.HandleUplink(peerOf(b.e), msg)
		return nil
	})
	// A replay may be an uncommitted failed notification overtaken by a newer
	// one. Do not acknowledge it merely because OSCORE rejected its sequence.
	if durable && errors.Is(err, oscore.ErrReplay) {
		return nop, err
	}
	return after, acceptErr
}

// forgetObservation requires mu and only removes the binding inspected by the caller.
func (o *OSCORE) forgetObservation(tok string, b *oscoreObs) {
	if o.obs[tok] == b && b != nil {
		delete(o.obs, tok)
		o.obsQueue.Remove(b.queue)
	}
}

// bindObservation keeps the request binding for notifications (RFC 8613 §8).
// A bounded round-robin cleanup amortizes removal of ended observations.
func (o *OSCORE) bindObservation(tok []byte, e *oscore.Entry, x *oscore.Exchange) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for i := 0; i < 2 && o.obsQueue.Len() > 0; i++ {
		item := o.obsQueue.Front()
		t := item.Value.(string)
		if o.knownObservation([]byte(t)) {
			o.obsQueue.MoveToBack(item)
		} else {
			o.forgetObservation(t, o.obs[t])
		}
	}
	t := string(tok)
	o.forgetObservation(t, o.obs[t])
	o.obs[t] = &oscoreObs{e: e, x: x, queue: o.obsQueue.PushBack(t)}
}

type oscorePeerKey struct {
	conn any // mux.Conn or CoAPWire
	e    *oscore.Entry
}

func (o *OSCORE) peer(cc mux.Conn, e *oscore.Entry) *oscorePeer {
	o.peerMu.Lock()
	defer o.peerMu.Unlock()
	k := oscorePeerKey{cc, e}
	if p, ok := o.peers.Load(k); ok {
		return p.(*oscorePeer)
	}
	do := func(ctx context.Context, prot message.Message) (message.Message, error) {
		pm := cc.AcquireMessage(ctx)
		// Not released to the pool: go-coap's block-wise cache can still read a sent message after Do/WriteMessage returns (data race on Reset).
		prot.MessageID, prot.Type = -1, message.Confirmable
		pm.SetMessage(prot)
		res, err := o.b.do(cc, pm)
		if err != nil {
			return message.Message{}, err
		}
		defer cc.ReleaseMessage(res)
		return PoolToMessage(res)
	}
	peer := &oscorePeer{base: o.b.peerOf(cc), do: do, o: o, e: e}
	if current, ok := o.Get(e.Name); !ok || current != e {
		return peer
	}
	p, loaded := o.peers.LoadOrStore(k, peer)
	if !loaded {
		if base, ok := peer.base.(*coapPeer); ok {
			base.protected.add(peer)
		}
		cc.AddOnClose(func() { o.peers.Delete(k) })
	}
	return p.(*oscorePeer)
}

// wirePeer is peer for a CoAPWire.
func (o *OSCORE) wirePeer(w CoAPWire, e *oscore.Entry) *oscorePeer {
	o.peerMu.Lock()
	defer o.peerMu.Unlock()
	peer := &oscorePeer{base: w, do: w.ExchangeCoAP, o: o, e: e}
	if current, ok := o.Get(e.Name); !ok || current != e {
		return peer
	}
	p, _ := o.peers.LoadOrStore(oscorePeerKey{w, e}, peer)
	return p.(*oscorePeer)
}

// oscorePeer is a session whose LwM2M traffic is OSCORE-protected with
// one security context.
type oscorePeer struct {
	base server.Peer
	do   func(ctx context.Context, prot message.Message) (message.Message, error) // one protected exchange
	o    *OSCORE
	e    *oscore.Entry
}

// Identity is the (D)TLS identity when the transport authenticated one
// (OSCORE over DTLS, OSC-08), else the OSCORE context's (OSCOREIdentity).
func (p *oscorePeer) Identity() server.Identity {
	if id := p.base.Identity(); id.Secure() {
		return id
	}
	id := OSCOREIdentity(p.e.Params())
	id.OSCOREEndpoint = p.e.Name
	return id
}

// CheckCredential refuses a context that is not the one of ep, or is no longer
// the stored credential, and a DTLS session under it whose PSK was revoked.
func (p *oscorePeer) CheckCredential(ep string) error {
	if g, ok := p.base.(server.GuardedPeer); ok {
		if err := g.Guard(func() error { return nil }); err != nil {
			return err
		}
	}
	if p.e.Name != ep {
		return server.ErrPeerRevoked
	}
	current, err := p.o.currentChecked(p.e)
	if err != nil {
		return err
	}
	if !current {
		p.o.discard(p.e)
		return server.ErrPeerRevoked
	}
	return nil
}

func (p *oscorePeer) Context() context.Context {
	if session, ok := p.base.(interface{ Context() context.Context }); ok {
		return session.Context()
	}
	return context.Background()
}
func (p *oscorePeer) RemoteAddr() net.Addr { return p.base.RemoteAddr() }
func (p *oscorePeer) Binding() string      { return p.base.Binding() }

// Exchange protects a request to the client (RFC 8613 §8.1) and verifies
// its response (§8.4), with one Echo retry (oscore.RoundTrip, OSC-04).
func (p *oscorePeer) Exchange(ctx context.Context, req *server.Message) (*server.Message, error) {
	plain, err := CoAPMessage(req)
	if err != nil {
		return nil, err
	}
	inner, err := oscore.RoundTrip(p.e.Context(), plain, func(prot message.Message, x *oscore.Exchange) (message.Message, error) {
		current, ok := p.o.Get(p.e.Name)
		if !ok || current != p.e {
			return message.Message{}, fmt.Errorf("OSCORE context revoked")
		}
		if x.Observe() {
			p.o.bindObservation(prot.Token, p.e, x)
		}
		return p.do(ctx, prot)
	})
	if err != nil {
		return nil, fmt.Errorf("coap: OSCORE: %w", err)
	}
	// Serialize acceptance with credential commits and context changes. Callers
	// can still process an accepted response after a subsequent commit.
	if p.o.CredentialSnapshot != nil {
		p.o.commitBarrier.RLock()
		defer p.o.commitBarrier.RUnlock()
	}
	if !p.o.current(p.e) {
		return nil, ErrOSCOREContextRevoked
	}
	return MessageFromCoAP(inner)
}

// CoAPMessage renders a Message as a plain CoAP message (a token is
// generated when it has none), e.g. to protect it with OSCORE on another
// binding.
func CoAPMessage(m *server.Message) (message.Message, error) {
	pm := pool.NewMessage(context.Background())
	if err := toPool(pm, m); err != nil {
		return message.Message{}, err
	}
	if len(m.Token) == 0 {
		tok, err := message.GetToken()
		if err != nil {
			return message.Message{}, err
		}
		pm.SetToken(tok)
	}
	return PoolToMessage(pm)
}

// MessageFromCoAP is the inverse of CoAPMessage.
func MessageFromCoAP(m message.Message) (*server.Message, error) {
	pm := pool.NewMessage(context.Background())
	pm.SetMessageID(m.MessageID)
	pm.SetToken(m.Token)
	return poolFromMessage(pm, m)
}

// PoolToMessage copies a go-coap pool message into a plain message.
func PoolToMessage(pm *pool.Message) (message.Message, error) {
	opts, err := pm.Options().Clone()
	if err != nil {
		return message.Message{}, err
	}
	body, err := pm.ReadBody()
	if err != nil {
		return message.Message{}, err
	}
	return message.Message{Code: pm.Code(), Token: append([]byte(nil), pm.Token()...), Options: opts,
		Payload: body, MessageID: pm.MessageID(), Type: pm.Type()}, nil
}

// poolFromMessage writes a decrypted message into pm (keeping its header)
// and converts it with FromPool.
func poolFromMessage(pm *pool.Message, in message.Message) (*server.Message, error) {
	pm.ResetOptionsTo(in.Options)
	pm.SetCode(in.Code)
	if len(in.Payload) > 0 {
		pm.SetBody(bytes.NewReader(in.Payload))
	} else {
		pm.SetBody(nil)
	}
	return FromPool(pm)
}

// toCoAPMessage renders a core response as an unprotected CoAP message.
func toCoAPMessage(r *server.Message) message.Message {
	m := message.Message{Code: r.Code, Payload: r.Payload}
	for _, l := range r.Location {
		m.Options = append(m.Options, message.Option{ID: message.LocationPath, Value: []byte(l)})
	}
	if r.Format != nil {
		m.Options = append(m.Options, message.Option{ID: message.ContentFormat, Value: uintValue(uint32(*r.Format))})
	}
	return m
}

func uintValue(v uint32) []byte {
	var b []byte
	for v > 0 {
		b = append([]byte{byte(v)}, b...)
		v >>= 8
	}
	return b
}

// segments splits the request path into its segments ("/" has none).
func segments(m *server.Message) []string {
	p := strings.Trim(m.Path, "/")
	if p == "" {
		return nil
	}
	return strings.Split(p, "/")
}
