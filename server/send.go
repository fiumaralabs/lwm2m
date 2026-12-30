package server

import (
	"log"
	"sync"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/codec"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

// UplinkCompletion is a test observation of a handler's receipt decision.
type UplinkCompletion struct {
	Token     []byte
	MessageID *uint16
	Outcome   string
	Reason    string
}

var uplinkCompletionHooks sync.Map // *Server -> func(UplinkCompletion)

// SetUplinkCompletionHookForTest installs a test-only hook; nil removes it.
// Install before delivering requests, and remove it when the test ends.
func (s *Server) SetUplinkCompletionHookForTest(h func(UplinkCompletion)) {
	if h == nil {
		uplinkCompletionHooks.Delete(s)
		return
	}
	uplinkCompletionHooks.Store(s, h)
}

// go-coap cache-hit duplicates never reach this handler, cannot persist a
// receipt here, and therefore emit no completion. For a wire test, receive
// the duplicate ACK, send a distinct notification, wait for its completion,
// then assert that the receipt count grew by exactly one.
func (s *Server) completion(m *Message) (func(), *UplinkCompletion) {
	h, ok := uplinkCompletionHooks.Load(s)
	if !ok {
		return func() {}, nil
	}
	e := &UplinkCompletion{Token: append([]byte(nil), m.Token...), Outcome: "rejected", Reason: "invalid or ignored uplink"}
	if m.MessageID != nil {
		mid := *m.MessageID
		e.MessageID = &mid
	}
	return func() { h.(func(UplinkCompletion))(*e) }, e
}

// DetailedUplinkEffectRecorder exposes the actual outcome only to the test hook.
type DetailedUplinkEffectRecorder interface {
	ProcessUplinkDetailed(*Registration, Peer, *Message, string, time.Time, func() error) (bool, error, string)
}

func setCompletion(e *UplinkCompletion, outcome string) {
	if e != nil {
		e.Outcome = outcome
		e.Reason = ""
	}
}

func (s *Server) runUplinkEffect(reg *Registration, peer Peer, m *Message, op string, at time.Time, effect func() error) (bool, error) {
	if r, ok := s.store.(ErrorAwareUplinkEffectRecorder); ok {
		return r.ProcessUplink(reg, peer, m, op, at, effect)
	}
	var effectErr error
	fresh, err := s.store.(UplinkEffectRecorder).ProcessUplink(reg, peer, m, op, at, func() { effectErr = effect() })
	if err != nil {
		return fresh, err
	}
	return fresh, effectErr
}

func (s *Server) completionProcess(e *UplinkCompletion, reg *Registration, peer Peer, m *Message, op string, at time.Time, effect func() error) error {
	if e != nil {
		if r, ok := s.store.(DetailedUplinkEffectRecorder); ok {
			_, err, outcome := r.ProcessUplinkDetailed(reg, peer, m, op, at, effect)
			setCompletion(e, outcome)
			return err
		}
	}
	fresh, err := s.runUplinkEffect(reg, peer, m, op, at, effect)
	// Legacy recorders report freshness, not whether a fresh receipt was stored.
	outcome := "unknown"
	if !fresh {
		outcome = "duplicate"
	}
	if err != nil {
		outcome = "error"
	}
	setCompletion(e, outcome)
	return err
}

// sendFormats are the Content-Formats Send may use (SEND-01).
var sendFormats = map[lwm2m.ContentFormat]bool{
	lwm2m.FormatSenMLJSON: true, lwm2m.FormatSenMLCBOR: true, lwm2m.FormatLwM2MCBOR: true,
}

// send accepts a client Send on /dp (C §6.4.6).
func (s *Server) send(peer Peer, m *Message) reply {
	acceptedAt, finishUplink := s.beginUplink()
	defer finishUplink()
	done, completion := s.completion(m)
	defer done()
	reg, ok, err := s.registrationForPeer(peer)
	if err != nil {
		return replyCode(codes.ServiceUnavailable)
	}
	if !ok {
		return replyCode(codes.BadRequest) // Send from an unregistered client
	}
	if !s.admittedIngress(reg, peer.Identity()) {
		return replyCode(codes.Forbidden)
	}
	if m.Format == nil || !sendFormats[*m.Format] {
		return replyCode(codes.BadRequest) // SEND-01: Content-Format is mandatory and limited
	}
	cf := *m.Format
	c, err := codec.For(cf)
	if err != nil {
		return replyCode(codes.BadRequest)
	}
	c = codec.WithRoot(c, reg.RootPath) // SenML names include the alternate path (GEN-08)
	nodes, err := c.Decode(lwm2m.Root, m.Payload, s.schema(reg))
	if err != nil || len(nodes) == 0 {
		return replyCode(codes.BadRequest)
	}
	for _, n := range nodes {
		if n.Prefix != "" {
			// SEND-03: a gateway's Send may carry objects of its end devices,
			// which are never registered (GW §8.3.3). Only a gateway has them.
			if !isGateway(reg) {
				return replyCode(codes.NotFound)
			}
			continue
		}
		if !sendTargetRegistered(reg, n.Path) {
			return replyCode(codes.NotFound) // SEND-02: object (instance) not registered
		}
	}
	// A legacy callback cannot signal persistence failure to its recorder.
	// Persist first so failure cannot commit a receipt. A retransmission may
	// repeat successful persistence, so that callback must be idempotent.
	if _, legacy := s.store.(UplinkEffectRecorder); legacy && s.cfg.OnSendPersist != nil {
		e := SendReceived{Registration: reg, ContentFormat: cf, Nodes: nodes}
		if err := s.cfg.OnSendPersist(e); err != nil {
			log.Printf("send persistence failed: %v", err)
			s.queues.wake(reg)
			s.emit(e)
			setCompletion(completion, "error")
			return replyCode(codes.Changed)
		}
		err := s.completionProcess(completion, reg, peer, m, "send", acceptedAt, func() error {
			s.queues.wake(reg)
			s.emit(e)
			return nil
		})
		if err != nil {
			return replyCode(codes.ServiceUnavailable)
		}
		return replyCode(codes.Changed)
	}
	if s.hasUplinkEffectRecorder() {
		err := s.completionProcess(completion, reg, peer, m, "send", acceptedAt, func() error {
			s.queues.wake(reg)
			e := SendReceived{Registration: reg, ContentFormat: cf, Nodes: nodes}
			var persistErr error
			if s.cfg.OnSendPersist != nil {
				persistErr = s.cfg.OnSendPersist(e)
			}
			s.emit(e)
			return persistErr
		})
		if err != nil {
			return replyCode(codes.ServiceUnavailable)
		}
		return replyCode(codes.Changed)
	}
	fresh, err := s.recordUplink(reg, peer, m, "send", acceptedAt)
	outcome := "recorded"
	if _, ok := s.store.(UplinkRecorder); !ok {
		outcome = "default_off"
	} else if !fresh {
		outcome = "duplicate"
	}
	if err != nil {
		outcome = "error"
	}
	setCompletion(completion, outcome)
	if err != nil {
		return replyCode(codes.ServiceUnavailable)
	}
	if !fresh {
		return replyCode(codes.Changed)
	}
	return reply{msg: status(codes.Changed), after: func() {
		s.queues.wake(reg)
		e := SendReceived{Registration: reg, ContentFormat: cf, Nodes: nodes}
		if s.cfg.OnSendPersist != nil {
			if err := s.cfg.OnSendPersist(e); err != nil {
				log.Printf("send persistence failed: %v", err)
			}
		}
		s.emit(e)
	}}
}

// sendTargetRegistered reports whether a Send node belongs to a registered
// object, and to a registered instance when the client listed instances.
func sendTargetRegistered(reg *Registration, p lwm2m.Path) bool {
	if p.Len() == 0 {
		return false
	}
	o, ok := reg.Object(p.Object())
	if !ok {
		return false
	}
	return p.Len() < 2 || len(o.Instances) == 0 || reg.HasInstance(p.Object(), p.Instance())
}

// registrationForPeer finds the registration speaking on peer: the one
// bound to this session, else the one with the same authenticated
// identity (or, for NoSec, the same address).
func (s *Server) registrationForPeer(peer Peer) (*Registration, bool, error) {
	id := peer.Identity()
	regs, err := s.registrations().AllChecked()
	for _, r := range regs {
		if r.peer == peer || r.Identity.Equal(id) {
			return r, true, nil
		}
	}
	return nil, false, err
}

func (s *Server) rememberFormat(reg *Registration, cf lwm2m.ContentFormat, single bool) {
	if single && (cf == lwm2m.FormatText || cf == lwm2m.FormatOpaque) {
		return
	}
	s.formats.Store(reg.ID, cf)
}

func (s *Server) learnedFormat(reg *Registration) (lwm2m.ContentFormat, bool) {
	v, ok := s.formats.Load(reg.ID)
	if !ok {
		return 0, false
	}
	return v.(lwm2m.ContentFormat), true
}
