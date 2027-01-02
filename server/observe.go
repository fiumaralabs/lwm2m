package server

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/plgd-dev/go-coap/v3/message"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

// Observation is an active Observe or Observe-Composite (C §6.4.1, §6.4.4).
type Observation struct {
	ID             string // token, hex
	RegistrationID string
	Endpoint       string
	Prefix         string       // Gateway end-device prefix of Paths[0], "" = the client (GW §8.3.1)
	Paths          []lwm2m.Path // one path, or the composite list
	Composite      bool
	Format         lwm2m.ContentFormat // composite request body format
	Accept         *lwm2m.ContentFormat
	Query          []string // 1.2 attributes in the Observe request (OBS-06)
	Created        time.Time

	token   message.Token
	client  Identity // of the registration; it does not change
	lastSeq uint32
	lastAt  time.Time
	haveSeq bool
	seqMu   sync.Mutex

	arrivedMu  sync.Mutex // not seqMu, which is held while storing
	arrivedSeq uint32
	arrivedAt  time.Time // zero: none

	ctx context.Context // ends with the observation; nil until asked for
	end context.CancelFunc
}

// observations indexes active observations by token.
type observations struct {
	mu          sync.Mutex
	byToken     map[string]*Observation
	lastDropLog time.Time
}

func newObservations() *observations {
	return &observations{byToken: map[string]*Observation{}}
}

func (o *observations) add(ob *Observation) {
	o.mu.Lock()
	o.byToken[string(ob.token)] = ob
	o.mu.Unlock()
}

func (o *observations) get(tok message.Token) (*Observation, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	ob, ok := o.byToken[string(tok)]
	return ob, ok
}

func (o *observations) remove(tok message.Token) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	ob, ok := o.byToken[string(tok)]
	if ok {
		o.removeLocked(ob)
	}
	return ok
}

func (o *observations) removeLocked(ob *Observation) {
	delete(o.byToken, string(ob.token))
	if ob.end != nil {
		ob.end()
	}
}

func (o *observations) removeRegistration(regID string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, ob := range o.byToken {
		if ob.RegistrationID == regID {
			o.removeLocked(ob)
		}
	}
}

func (o *observations) forRegistration(regID string) []*Observation {
	o.mu.Lock()
	defer o.mu.Unlock()
	var out []*Observation
	for _, ob := range o.byToken {
		if ob.RegistrationID == regID {
			out = append(out, ob)
		}
	}
	return out
}

// Observations lists the active observations of an endpoint.
func (s *Server) Observations(ep string) []*Observation {
	reg, ok := s.store.ByEndpoint(ep)
	if !ok {
		return nil
	}
	return s.obs.forRegistration(reg.ID)
}

// ObserveOptions: Accept selects the notification format; Query carries
// 1.2 notification attributes in the request (OBS-06, OBS-05). Prefix
// observes an object of that end device of a gateway (GW §8.3.1).
type ObserveOptions struct {
	Accept *lwm2m.ContentFormat
	Query  []string
	Prefix string
}

// Observe starts observing p (OBS-01). The first response carries the
// current value; later values arrive as Notification events.
func (s *Server) Observe(ctx context.Context, ep string, p lwm2m.Path, o ObserveOptions) (*Observation, *Response, error) {
	reg, err := s.lookup(ep)
	if err != nil {
		return nil, nil, err
	}
	if p.IsRoot() {
		return nil, nil, fmt.Errorf("%w: Observe on / (use ObserveComposite)", ErrBadRequest)
	}
	if len(o.Query) > 0 && reg.Version != "1.2" {
		return nil, nil, fmt.Errorf("%w: attributes in Observe need a 1.2 client (OBS-06)", ErrBadRequest)
	}
	if err := checkAttributes(p, o.Query); err != nil {
		return nil, nil, err // ATT-06: Observe parameters obey the same rules
	}
	if err := s.checkKnownEndDevice(ctx, reg, o.Prefix); err != nil {
		return nil, nil, err
	}
	ob := s.newObservation(reg, []lwm2m.Path{p}, false)
	ob.Accept, ob.Query, ob.Prefix = o.Accept, o.Query, o.Prefix
	zero := uint32(0)
	return s.startObservation(ctx, reg, ob, request{method: codes.GET, prefix: o.Prefix, path: p, query: o.Query, accept: o.Accept, observe: &zero, token: ob.token, schemaOf: p})
}

// ObserveComposite observes several paths with FETCH on / (OBS-05).
func (s *Server) ObserveComposite(ctx context.Context, ep string, paths []lwm2m.Path, o CompositeOptions) (*Observation, *Response, error) {
	return s.ObserveCompositeWithPrefix(ctx, ep, paths, o, "")
}

// ObserveCompositeWithPrefix observes paths on an end device of a gateway.
func (s *Server) ObserveCompositeWithPrefix(ctx context.Context, ep string, paths []lwm2m.Path, o CompositeOptions, prefix string) (*Observation, *Response, error) {
	reg, err := s.lookup(ep)
	if err != nil {
		return nil, nil, err
	}
	if err := s.checkKnownEndDevice(ctx, reg, prefix); err != nil {
		return nil, nil, err
	}
	for _, p := range paths {
		if err := validateTarget(request{path: p}); err != nil {
			return nil, nil, err
		}
	}
	reqCF, acc := o.formats()
	if !compositeAccept[acc] {
		return nil, nil, fmt.Errorf("%w: composite notifications are LwM2M CBOR or SenML, not %v", ErrBadRequest, acc)
	}
	pathReg := *reg
	if prefix != "" {
		pathReg.RootPath += "/" + prefix
	}
	body, err := encodePaths(&pathReg, reqCF, paths)
	if err != nil {
		return nil, nil, err
	}
	ob := s.newObservation(reg, paths, true)
	ob.Format, ob.Accept, ob.Prefix = reqCF, &acc, prefix
	zero := uint32(0)
	ob, resp, err := s.startObservation(ctx, reg, ob, request{method: codeFETCH, path: lwm2m.Root, cf: &reqCF, accept: &acc, body: body, observe: &zero, token: ob.token, schemaOf: lwm2m.Root})
	if resp != nil {
		resp.DecodeErr = errors.Join(resp.DecodeErr, ownPrefix(resp.Nodes, prefix))
	}
	return ob, resp, err
}

func (s *Server) newObservation(reg *Registration, paths []lwm2m.Path, composite bool) *Observation {
	tok, err := message.GetToken()
	if err != nil {
		panic(err)
	}
	return &Observation{
		ID:             fmt.Sprintf("%x", []byte(tok)),
		RegistrationID: reg.ID,
		Endpoint:       reg.Endpoint,
		Paths:          paths,
		Composite:      composite,
		Created:        s.cfg.Now(),
		token:          tok,
		client:         reg.Identity,
	}
}

// startObservation registers the token before sending, so a notification
// racing the first response is still recognised.
func (s *Server) startObservation(ctx context.Context, reg *Registration, ob *Observation, rq request) (*Observation, *Response, error) {
	s.obs.add(ob)
	resp, err := s.exchange(ctx, reg, rq)
	if err != nil {
		s.obs.remove(ob.token)
		return nil, nil, err
	}
	if !resp.Success() {
		s.obs.remove(ob.token) // the client refused: nothing to observe
		return nil, resp, nil
	}
	return ob, resp, nil
}

// CancelObservation ends an observation. active sends a cancel to the
// client (GET/FETCH with Observe=1, OBS-02/OBS-05); passive only forgets
// it, and the next notification is answered with Reset (OBS-02, int-302).
func (s *Server) CancelObservation(ctx context.Context, ob *Observation, active bool) (*Response, error) {
	reg, ok, err := s.registrations().ByIDChecked(ob.RegistrationID)
	if err != nil {
		return nil, err
	}
	if !s.obs.remove(ob.token) {
		return nil, fmt.Errorf("%w: unknown observation", ErrBadRequest)
	}
	if !active && ok && reg.peer != nil && reg.peer.Binding() == "T" {
		active = true // reliable transports have no Reset: cancel explicitly (RFC 8323 §7.4)
	}
	if !active {
		return nil, nil
	}
	if !ok {
		return nil, ErrNotRegistered
	}
	one := uint32(1)
	if ob.Composite {
		pathReg := *reg
		if ob.Prefix != "" {
			pathReg.RootPath += "/" + ob.Prefix
		}
		body, err := encodePaths(&pathReg, ob.Format, ob.Paths) // exactly the same list (OBS-05)
		if err != nil {
			return nil, err
		}
		cf := ob.Format
		return s.exchange(ctx, reg, request{method: codeFETCH, path: lwm2m.Root, cf: &cf, accept: ob.Accept, body: body, observe: &one, token: ob.token, schemaOf: lwm2m.Root})
	}
	return s.exchange(ctx, reg, request{method: codes.GET, prefix: ob.Prefix, path: ob.Paths[0], accept: ob.Accept, observe: &one, token: ob.token, schemaOf: ob.Paths[0]})
}

// handleNotification processes a notification for a known observation;
// others are ignored here (the CoAP binding answers them with Reset).
func (s *Server) handleNotification(peer Peer, m *Message) {
	if err := s.AcceptNotification(peer, m); err != nil {
		log.Printf("admission: notification processing failed: %v", err)
	}
}

// AcceptNotification processes a Notify. A failed effect leaves the sequence
// unchanged. A retry can still be suppressed by a legacy receipt recorder;
// ErrorAwareUplinkEffectRecorder can leave the receipt uncommitted on failure.
// Bindings may ACK before this method runs and suppress wire retransmissions.
func (s *Server) AcceptNotification(peer Peer, m *Message) error {
	done, completion := s.completion(m)
	defer done()
	ob, ok := s.obs.get(m.Token)
	if !ok {
		return nil
	}
	reg, ok, err := s.registrations().ByIDChecked(ob.RegistrationID)
	if err != nil {
		return err
	}
	if !ok {
		return nil
	}
	id := peer.Identity()
	if !reg.Identity.SameSecurity(id) {
		return nil // another peer knows the token (#998)
	}
	switch s.refusedSender(peer, reg.Endpoint) {
	case 0:
	case codes.ServiceUnavailable:
		return fmt.Errorf("check credential: %w", ErrRegistrationUnavailable) // not acknowledged: sent again
	default:
		return nil // the credentials of the device changed (#1080)
	}
	if !s.admittedIngress(reg, id) {
		now := time.Now()
		s.obs.mu.Lock()
		shouldLog := s.obs.lastDropLog.IsZero() || now.Sub(s.obs.lastDropLog) >= time.Minute
		if shouldLog {
			s.obs.lastDropLog = now
		}
		s.obs.mu.Unlock()
		if shouldLog {
			log.Print("admission: dropped notification (rate limited)")
		}
		return nil
	}
	base := lwm2m.Root
	if !ob.Composite {
		base = ob.Paths[0]
	}
	resp := s.decodeResponse(reg, m, ob.Prefix, base)
	// Only successful, decodable Observe values are logical Notify traffic.
	ob.seqMu.Lock()
	now, finishUplink := s.beginUplink()
	defer finishUplink()
	at := m.Received
	if at.IsZero() {
		at = now
	}
	if m.Observe != nil && ob.haveSeq && !newerNotification(ob.lastSeq, *m.Observe, ob.lastAt, at) {
		ob.seqMu.Unlock()
		return nil
	}
	if m.Observe != nil && resp.Success() && resp.DecodeErr == nil {
		n := Notification{Registration: reg, Observation: ob, Response: resp}
		unlocked := false
		var persistErr error
		err := s.processUplink(completion, reg, peer, m, "notify", now, func(key string) error {
			n.ReceiptKey = key
			if s.cfg.OnNotificationPersist != nil {
				persistErr = s.cfg.OnNotificationPersist(n)
			}
			if persistErr == nil {
				ob.lastSeq, ob.lastAt, ob.haveSeq = *m.Observe, at, true
			}
			ob.seqMu.Unlock()
			unlocked = true
			s.queues.wake(reg)
			s.emit(n)
			return persistErr
		})
		if !unlocked {
			ob.seqMu.Unlock()
		}
		if err == nil { // a recorder may keep a failed effect to itself
			err = persistErr
		}
		if err != nil {
			log.Printf("notification persistence failed: %v", err)
			return err
		}
		return nil
	}
	if m.Observe != nil {
		ob.lastSeq, ob.lastAt, ob.haveSeq = *m.Observe, at, true
	}
	ob.seqMu.Unlock()
	s.queues.wake(reg) // a notification means the client is awake (QM-03)
	n := Notification{Registration: reg, Observation: ob, Response: resp}
	if s.cfg.OnNotificationPersist != nil {
		if err := s.cfg.OnNotificationPersist(n); err != nil {
			log.Printf("notification persistence failed: %v", err)
		}
	}
	s.emit(n)
	if !resp.Success() {
		s.obs.remove(ob.token) // an error notification ends the observation (RFC 7641 §3.2)
	}
	return nil
}

// KnownObservation reports whether a token belongs to an active
// observation. Bindings answer notifications for other tokens with their
// cancel mechanism: Reset over CoAP/UDP, Cancel-Observe over MQTT (OBS-02).
func (s *Server) KnownObservation(tok []byte) bool {
	_, ok := s.obs.get(tok)
	return ok
}

// ObservationIdentity returns the identity of the client that the observation
// with token tok was started on. Bindings treat a notification from a peer
// without the same security (Identity.SameSecurity) like one for an unknown
// token, except that an unprotected one for an OSCORE observation is dropped
// without a Reset if it may be forged in the name of the device.
func (s *Server) ObservationIdentity(tok []byte) (Identity, bool) {
	ob, ok := s.obs.get(tok)
	if !ok {
		return Identity{}, false
	}
	return ob.client, true
}

// ForgetObservation passively cancels an observation by token. Subsequent
// notifications are handled by the binding's unknown-token cancel mechanism.
func (s *Server) ForgetObservation(tok []byte) {
	s.obs.remove(tok)
}

// ObservationContext returns a context that ends with the observation with
// token tok, and has ended if there is none.
func (s *Server) ObservationContext(tok []byte) context.Context {
	s.obs.mu.Lock()
	defer s.obs.mu.Unlock()
	ob, ok := s.obs.byToken[string(tok)]
	if !ok {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		return ctx
	}
	if ob.ctx == nil {
		ob.ctx, ob.end = context.WithCancel(context.Background())
	}
	return ob.ctx
}

// NoteNotification notes that a notification with Observe value seq arrived at
// time at for the observation with token tok. It reports whether it is newer
// than all that arrived before (RFC 7641 §3.4), delivered or not. A binding asks before
// it fetches the rest of a notification: with the blocks that a client serves
// now, only the newest one can be completed.
func (s *Server) NoteNotification(tok []byte, seq uint32, at time.Time) bool {
	ob, ok := s.obs.get(tok)
	if !ok {
		return false
	}
	ob.arrivedMu.Lock()
	defer ob.arrivedMu.Unlock()
	if !ob.arrivedAt.IsZero() && !newerNotification(ob.arrivedSeq, seq, ob.arrivedAt, at) {
		return false
	}
	ob.arrivedSeq, ob.arrivedAt = seq, at
	return true
}

// ObservationRequest returns the request of the observation with token tok,
// without Observe and token: a binding asks with it for the further blocks of
// a notification (RFC 7959 §2.6).
func (s *Server) ObservationRequest(tok []byte) (*Message, error) {
	ob, ok := s.obs.get(tok)
	if !ok {
		return nil, fmt.Errorf("%w: unknown observation", ErrBadRequest)
	}
	reg, ok, err := s.registrations().ByIDChecked(ob.RegistrationID)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrNotRegistered
	}
	if !ob.Composite {
		return &Message{Code: codes.GET, Path: uriPath(reg, ob.Prefix, ob.Paths[0]), Query: ob.Query, Accept: ob.Accept}, nil
	}
	pathReg := *reg
	if ob.Prefix != "" {
		pathReg.RootPath += "/" + ob.Prefix
	}
	body, err := encodePaths(&pathReg, ob.Format, ob.Paths)
	if err != nil {
		return nil, err
	}
	cf := ob.Format
	return &Message{Code: codeFETCH, Path: uriPath(reg, "", lwm2m.Root), Format: &cf, Accept: ob.Accept, Payload: body}, nil
}

// newerNotification implements RFC 7641 §3.4.
func newerNotification(v1, v2 uint32, t1, t2 time.Time) bool {
	const half = 1 << 23
	return (v1 < v2 && v2-v1 < half) || (v1 > v2 && v1-v2 > half) || t2.After(t1.Add(128*time.Second))
}
