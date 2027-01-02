package server

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/internal/regparam"
	"github.com/fiumaralabs/lwm2m/link"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

var versionRE = regexp.MustCompile(`^1\.([012])(\.\d+)?$`)

// replayLookup verifies the cached location still names a live registration.
func (s *Server) replayLookup(key [32]byte, id Identity) (*Registration, error) {
	s.replayMu.Lock()
	entry, ok := s.replays.get(key)
	if ok && !time.Now().Before(entry.at.Add(replayLifetime)) {
		s.replays.remove(key)
		ok = false
	}
	s.replayMu.Unlock()
	if !ok {
		if store, direct := s.store.(*MemoryStore); direct {
			entry, ok = store.lookupReplay(key)
		}
	}
	if !ok {
		return nil, nil
	}
	current, live, err := s.registrations().ByIDChecked(entry.registration.ID)
	if err != nil {
		return nil, err
	}
	if !live || current.Expired(s.cfg.Now()) || !current.Identity.Equal(id) {
		s.replayMu.Lock()
		s.replays.remove(key)
		s.replayMu.Unlock()
		if store, direct := s.store.(*MemoryStore); direct {
			store.forgetReplay(key)
		}
		return nil, nil
	}
	return current, nil
}

func (s *Server) replayRemember(key [32]byte, reg *Registration) {
	s.replayMu.Lock()
	defer s.replayMu.Unlock()
	now := time.Now()
	s.replays.prune(now, replayLifetime)
	s.replays.put(key, reg, now)
	if s.replayTimer == nil {
		s.replayTimer = time.AfterFunc(replayLifetime, s.expireReplayCache)
	}
}

func (s *Server) expireReplayCache() {
	s.replayMu.Lock()
	defer s.replayMu.Unlock()
	s.replays.prune(time.Now(), replayLifetime)
	s.replayTimer = nil
	if next, ok := s.replays.oldest(); ok {
		s.replayTimer = time.AfterFunc(time.Until(next.at.Add(replayLifetime)), s.expireReplayCache)
	}
}

// normaliseVersion maps the lwm2m= parameter to "1.0", "1.1" or "1.2";
// ok=false for versions this server does not support (REG-04).
func normaliseVersion(v string) (string, bool) {
	m := versionRE.FindStringSubmatch(v)
	if m == nil {
		return "", false
	}
	return "1." + m[1], true
}

// pidKeys renders Profile IDs as cache keys ("6:1234abcd", "oma:x").
func pidKeys(ids []regparam.ProfileID) []string {
	out := make([]string, len(ids))
	for i, id := range ids {
		if id.Kind == "dynamic" {
			out[i] = strconv.Itoa(int(id.Suite)) + ":" + id.Hash
		} else {
			out[i] = id.Kind + ":" + id.Value
		}
	}
	return out
}

func seconds(n uint32) time.Duration { return time.Duration(n) * time.Second }

// linkPayload returns the request body and checks that, when present, it
// is application/link-format (REG-07). A missing Content-Format is
// tolerated (Wakaama sends Update payloads without one, client-ecosystem
// T-list).
func linkPayload(m *Message) ([]byte, bool) {
	if len(bytes.TrimSpace(m.Payload)) == 0 {
		return nil, true
	}
	if m.Format != nil && *m.Format != lwm2m.FormatLinkFormat {
		return nil, false
	}
	return m.Payload, true
}

// reply is a response plus actions to run once it has been sent (events,
// queue wake-up), so DM requests triggered by events follow the reply
// (GEN-10).
type reply struct {
	msg   *Message
	after func()
}

func replyCode(c codes.Code) reply { return reply{msg: status(c)} }

// failureCode tells a temporary store failure, which the client may retry,
// from a refusal.
func failureCode(err error) codes.Code {
	if errors.Is(err, ErrRegistrationUnavailable) {
		return codes.ServiceUnavailable
	}
	return codes.Forbidden
}

// registerFingerprint uses request bytes rather than resolved profile state, so
// a retry after a restart does not depend on the server's profile cache.
func registerFingerprint(ep string, id Identity, m *Message) [32]byte {
	var identity []byte
	switch id.Mode {
	case ModeBroker:
		identity = []byte(id.BrokerPrincipal)
	case ModeOSCORE:
		identity = []byte(fmt.Sprintf("%x/%x", id.OSCOREIDContext, id.OSCORESenderID))
	case ModePSK:
		identity = []byte(id.PSKIdentity)
	case ModeRPK:
		identity = id.PublicKey
	case ModeX509:
		if id.Cert != nil {
			identity = id.Cert.Raw
		}
	default:
		identity = []byte(id.Addr)
	}
	query := slices.Clone(m.Query)
	slices.Sort(query)
	queryBytes := make([][]byte, len(query))
	for i, option := range query {
		queryBytes[i] = []byte(option)
	}
	// Byte strings preserve arbitrary CoAP option and identity octets in JSON.
	// This fixed schema contains only JSON-supported values, so Marshal cannot fail.
	canonical, _ := json.Marshal(struct {
		Endpoint []byte
		Mode     SecurityMode
		Identity []byte
		Query    [][]byte
		Payload  []byte
	}{[]byte(ep), id.Mode, identity, queryBytes, m.Payload})
	return sha256.Sum256(canonical)
}

// registerExchange binds a datagram to its authenticated identity, network peer,
// request content, token and message ID. IDs may be reused after exchange expiry.
func registerExchange(peer Peer, m *Message, fingerprint [32]byte) *[32]byte {
	if m.MessageID == nil || peer.RemoteAddr() == nil {
		return nil
	}
	canonical, _ := json.Marshal(struct {
		Fingerprint [32]byte
		Binding     string
		Peer        string
		MessageID   uint16
		Token       []byte
		Format      *lwm2m.ContentFormat
	}{fingerprint, peer.Binding(), peer.RemoteAddr().String(), *m.MessageID, m.Token, m.Format})
	exchange := sha256.Sum256(canonical)
	return &exchange
}

func (s *Server) register(peer Peer, m *Message) reply {
	p, err := regparam.ParseRegister(m.Query)
	if err != nil {
		// A version this server does not know is 4.12 even when the rest is
		// malformed, so clients can fall back (REG-04, Anjay C12).
		if v := versionParam(m.Query); v != "" {
			if _, ok := normaliseVersion(v); !ok {
				return replyCode(codes.PreconditionFailed)
			}
		}
		return replyCode(codes.BadRequest) // REG-06: missing mandatory or unknown parameter
	}
	version, ok := normaliseVersion(*p.Version)
	if !ok {
		return replyCode(codes.PreconditionFailed) // REG-04
	}

	id := peer.Identity()
	var epName string
	if p.Endpoint != nil {
		epName = *p.Endpoint
	}
	ep, code := s.authenticateEndpoint(epName, id)
	if code != 0 {
		return replyCode(code)
	}
	arrived := m.Received
	if arrived.IsZero() {
		arrived = time.Now()
	}
	unlock := s.registrationLocks.lock(ep)
	defer unlock()
	// Recheck credentials after waiting for the endpoint lock.
	if code := s.checkCredential(peer, ep); code != 0 {
		return replyCode(code)
	}
	exchange := registerExchange(peer, m, registerFingerprint(ep, id, m))
	if exchange != nil {
		var cached *Registration
		if err := guardPeer(peer, func() (err error) { cached, err = s.replayLookup(*exchange, id); return err }); err != nil {
			return replyCode(failureCode(err))
		}
		if cached != nil {
			return reply{msg: &Message{Code: codes.Created, Location: []string{"rd", cached.ID}}}
		}
	}
	// Wait with the endpoint's lock held: its retransmits then queue for the lock
	// and get the answer above, instead of taking a slot each.
	waited, ok := s.acquireAdmission(arrived)
	if !ok {
		return replyCode(codes.ServiceUnavailable)
	}
	defer s.releaseAdmission()
	if waited { // the credentials may have changed meanwhile
		if code := s.checkCredential(peer, ep); code != 0 {
			return replyCode(code)
		}
	}
	if s.cfg.Authorize != nil && !s.cfg.Authorize(ep, id) {
		return replyCode(codes.Forbidden)
	}

	payload, ok := linkPayload(m)
	if !ok {
		return replyCode(codes.BadRequest)
	}
	objs, root, cfs, err := parseObjectLinks(payload)
	if err != nil {
		return replyCode(codes.BadRequest)
	}
	pids := pidKeys(p.ProfileIDs)
	if len(pids) > 0 {
		resolved, ok := s.resolveProfiles(pids)
		if !ok && payload == nil {
			return replyCode(codeConflict) // PROF-06
		}
		objs = mergeObjects(objs, resolved)
	} else if payload == nil && version == "1.2" {
		return replyCode(codeConflict) // PROF-08: no way to determine the object list
	}

	binding := "U" // REG-18 default
	if p.Binding != nil {
		binding = p.Binding.Transports
	}
	var sms string
	if p.SMS != nil {
		sms = *p.SMS
	}
	now := s.cfg.Now()
	reg := &Registration{
		ID:             newRegistrationID(),
		Endpoint:       ep,
		Version:        version,
		Lifetime:       seconds(*p.Lifetime),
		Binding:        binding,
		QueueMode:      p.Queue,
		SMS:            sms,
		ProfileIDs:     pids,
		Objects:        objs,
		RawLinks:       string(payload),
		RootPath:       root,
		ContentFormats: cfs,
		Identity:       id,
		Addr:           peer.RemoteAddr(),
		RegisteredAt:   now,
		LastUpdate:     now,
		peer:           peer,
		models:         &registrationModels{},
	}
	// Stores may serialize registrations, so retain the lifecycle state separately.
	// Publish it before Add: expiry or deregistration can race a committed Add.
	candidate := reg
	s.modelStates.Store(candidate.ID, candidate.models)
	s.sessions.begin(candidate.ID)
	var old *Registration
	var replayed bool
	var previous *Registration
	if err := guardPeer(peer, func() error {
		if _, ok := s.store.(CommittedRegistrationPublisher); ok {
			var err error
			if previous, _, err = s.registrations().ByEndpointChecked(ep); err != nil {
				return err
			}
		}
		if checked, ok := s.store.(ContextCheckedAdder); ok {
			var err error
			ctx := RegisterContext{Endpoint: ep, Identity: id, Fingerprint: registerFingerprint(ep, id, m)}
			ctx.Exchange = registerExchange(peer, m, ctx.Fingerprint)
			old, err = checked.AddCheckedContext(ctx, reg)
			if err == nil {
				if publisher, ok := s.store.(CommittedRegistrationPublisher); ok {
					publisher.PublishCommitted(reg)
				}
			}
			return err
		}
		if checked, ok := s.store.(CheckedAdder); ok {
			var err error
			old, err = checked.AddChecked(reg)
			if err == nil {
				if publisher, ok := s.store.(CommittedRegistrationPublisher); ok {
					publisher.PublishCommitted(reg)
				}
			}
			return err
		}
		if checked, ok := s.store.(*MemoryStore); ok && exchange != nil {
			ctx := RegisterContext{Endpoint: ep, Identity: id, Fingerprint: registerFingerprint(ep, id, m)}
			ctx.Exchange = registerExchange(peer, m, ctx.Fingerprint)
			var err error
			reg, old, replayed, err = checked.AddCheckedReplay(ctx, reg)
			if err == nil && !replayed {
				if publisher, ok := s.store.(CommittedRegistrationPublisher); ok {
					publisher.PublishCommitted(reg)
				}
			}
			return err
		}
		old = s.store.Add(reg)
		return nil
	}); err != nil {
		s.sessions.abort(candidate.ID)
		s.modelStates.Delete(candidate.ID)
		candidate.models.end(candidate.ID)
		return replyCode(failureCode(err))
	}
	if replayed {
		s.sessions.abort(candidate.ID)
		s.modelStates.Delete(candidate.ID)
		candidate.models.end(candidate.ID)
		return reply{msg: &Message{Code: codes.Created, Location: []string{"rd", reg.ID}}}
	}
	// A credential change commits first and then removes the registration. So
	// either that removes reg, or the change is seen here (#1079).
	if code := s.refusedSender(peer, ep); code != 0 {
		if _, _, err := s.registrations().RemoveChecked(reg.ID); err != nil {
			log.Printf("remove registration after a credential change: %v", err) // its messages are refused
		}
		s.dropClientState(reg)
		if old == nil {
			return replyCode(code)
		}
		s.dropClientState(old)
		return reply{msg: status(code), after: func() { s.emit(Deregistered{Registration: old, Reason: ReasonRemoved}) }}
	}
	s.sessions.commit(reg.ID, peer)
	if exchange != nil {
		s.replayRemember(*exchange, reg)
	}
	if old != nil && previous != nil && old.ID == previous.ID {
		old = previous
	}
	if len(pids) > 0 && payload != nil {
		s.learnProfiles(pids, objs) // PROF-11: learn only from committed registrations
	}
	if old != nil {
		s.queues.handover(old.ID, reg.ID) // before dropClientState: queued requests follow the new registration (T24)
		s.dropClientState(old)
	}
	wasAsleep := s.queues.markAwake(reg) // awake at once; waiters go after the reply (GEN-10)
	return reply{
		msg: &Message{Code: codes.Created, Location: []string{"rd", reg.ID}},
		after: func() {
			_ = guardPeer(peer, func() error { s.emit(Registered{Registration: reg, Replaced: old}); return nil })
			s.queues.release(reg, wasAsleep)
		},
	}
}

// authenticateEndpoint resolves the endpoint name and checks it against the
// authenticated identity (REG-02, SEC-06, SEC-07). It returns a non-zero
// CoAP code to reject.
func (s *Server) authenticateEndpoint(ep string, id Identity) (string, codes.Code) {
	if ep == "" {
		derived, ok, err := endpointFromIdentity(CheckedSecurity(s.security), id)
		if err != nil {
			return "", codes.ServiceUnavailable
		}
		if !ok {
			return "", codes.BadRequest // REG-02: ep needed without an authenticated identifier
		}
		ep = derived
	}
	si, has, err := CheckedSecurity(s.security).ByEndpointChecked(ep)
	if err != nil {
		return "", codes.ServiceUnavailable
	}
	if id.Mode == ModeBroker {
		if id.BrokerPrincipal == "" || id.BrokerPrincipal != ep {
			return "", codes.BadRequest
		}
	} else if id.Mode == ModeOSCORE {
		// The OSCORE layer verified the context and bound its endpoint.
		if has || id.OSCOREEndpoint == "" || id.OSCOREEndpoint != ep {
			return "", codes.BadRequest
		}
	} else if id.Secure() {
		if !has || !si.Matches(id) {
			return "", codes.BadRequest // SEC-06: ep does not match the authenticated identity
		}
	} else if has {
		return "", codes.BadRequest // SEC-07: credentials exist, NoSec is not this client
	}
	return ep, 0
}

// checkCredential checks that the messages of peer are protected with the
// credentials that ep has now. It returns a non-zero CoAP code to reject.
func (s *Server) checkCredential(peer Peer, ep string) codes.Code {
	if _, code := s.authenticateEndpoint(ep, peer.Identity()); code != 0 {
		return code
	}
	if p, ok := peer.(CredentialPeer); ok {
		if err := p.CheckCredential(ep); errors.Is(err, ErrRegistrationUnavailable) {
			return codes.ServiceUnavailable
		} else if err != nil {
			return codes.Unauthorized
		}
		return 0
	}
	return s.oscoreRequired(ep) // no OSCORE on this peer
}

// refusedSender is checkCredential for the client of an existing registration:
// it was that client when it registered, and its credentials changed since, so
// the answer is 4.01 (#1080).
func (s *Server) refusedSender(peer Peer, ep string) codes.Code {
	code := s.checkCredential(peer, ep)
	if code == codes.BadRequest {
		return codes.Unauthorized
	}
	return code
}

func (s *Server) location(peer Peer, m *Message, id string) reply {
	reg, found, err := s.registrations().ByIDChecked(id)
	if err != nil {
		return replyCode(codes.ServiceUnavailable)
	}
	if !found {
		return replyCode(codes.NotFound) // REG-13/14/16: unknown or removed location
	}
	switch m.Code {
	case codes.POST:
		return s.update(peer, m, reg)
	case codes.DELETE:
		return s.deregister(reg, peer)
	}
	return replyCode(codes.MethodNotAllowed)
}

// sameClient reports whether a request on a registration's location comes
// from the registered client. Secured registrations require the same
// authenticated identity on any session or address (C2). NoSec
// registrations are bound to the address (REG-17).
func sameClient(reg *Registration, peer Identity) bool {
	return reg.Identity.Equal(peer)
}

func (s *Server) update(peerConn Peer, m *Message, reg *Registration) reply {
	unlock := s.registrationLocks.lock(reg.Endpoint)
	defer unlock()
	peer := peerConn.Identity()
	if !sameClient(reg, peer) {
		if reg.Identity.Secure() {
			return replyCode(codes.BadRequest)
		}
		return replyCode(codes.NotFound) // NoSec address change: client must Register again (REG-17)
	}
	if code := s.refusedSender(peerConn, reg.Endpoint); code != 0 {
		return replyCode(code)
	}
	if !s.admittedIngress(reg, peer) {
		return replyCode(codes.Forbidden)
	}
	p, err := regparam.ParseUpdate(m.Query, reg.Version)
	if err != nil {
		return replyCode(codes.BadRequest) // REG-14
	}
	payload, ok := linkPayload(m)
	if !ok {
		return replyCode(codes.BadRequest)
	}
	var objs []link.Object
	var root string
	var cfs []lwm2m.ContentFormat
	if payload != nil {
		var err error
		objs, root, cfs, err = parseObjectLinks(payload)
		if err != nil {
			return replyCode(codes.BadRequest)
		}
	}
	pids := pidKeys(p.ProfileIDs)
	newList := payload != nil
	if len(pids) > 0 { // PROF-09
		resolved, ok := s.resolveProfiles(pids)
		if !ok && payload == nil {
			return replyCode(codeConflict)
		}
		objs = mergeObjects(objs, resolved)
		newList = true
	}

	prev := reg
	r := *reg // registrations are immutable once stored; Update stores a copy
	if p.Lifetime != nil {
		r.Lifetime = seconds(*p.Lifetime)
	}
	if p.Binding != nil {
		r.Binding = p.Binding.Transports
		r.QueueMode = p.Queue // a new binding restates queue mode
	} else if p.Queue {
		r.QueueMode = true
	}
	if p.SMS != nil {
		r.SMS = *p.SMS
	}
	if len(pids) > 0 {
		r.ProfileIDs = pids
	}
	if newList {
		r.Objects = objs // REG-15: a list replaces, it is not a delta
		r.RawLinks = string(payload)
		r.RootPath = root
		r.ContentFormats = cfs
	}
	r.LastUpdate = s.cfg.Now()
	r.Addr = peerConn.RemoteAddr()
	r.peer = peerConn
	reg = &r
	var updated bool
	s.sessions.begin(reg.ID)
	if err := guardPeer(peerConn, func() (err error) { updated, err = s.registrations().UpdateChecked(reg); return err }); err != nil {
		s.sessions.abort(reg.ID)
		return replyCode(failureCode(err))
	}
	if !updated {
		s.sessions.drop(reg.ID)
		return replyCode(codes.NotFound) // removed concurrently
	}
	s.sessions.commit(reg.ID, peerConn)
	wasAsleep := s.queues.markAwake(reg) // awake at once; waiters go after the reply (GEN-10)
	return reply{msg: status(codes.Changed), after: func() {
		_ = guardPeer(peerConn, func() error { s.emit(Updated{Registration: reg, Previous: *prev}); return nil })
		s.queues.release(reg, wasAsleep)
	}}
}

func (s *Server) deregister(reg *Registration, peer Peer) reply {
	unlock := s.registrationLocks.lock(reg.Endpoint)
	defer unlock()
	if !sameClient(reg, peer.Identity()) {
		// int-105: a NoSec registration with no credentials on file can be
		// removed from any address; secured ones only by their identity.
		_, hasCreds, err := CheckedSecurity(s.security).ByEndpointChecked(reg.Endpoint)
		if err != nil {
			return replyCode(codes.ServiceUnavailable)
		}
		if reg.Identity.Secure() || hasCreds {
			return replyCode(codes.BadRequest)
		}
	}
	if code := s.refusedSender(peer, reg.Endpoint); code != 0 {
		return replyCode(code)
	}
	if _, ok, err := s.registrations().RemoveChecked(reg.ID); err != nil {
		return replyCode(codes.ServiceUnavailable)
	} else if !ok {
		return replyCode(codes.NotFound)
	}
	s.dropClientState(reg)
	return reply{msg: status(codes.Deleted), after: func() {
		s.emit(Deregistered{Registration: reg, Reason: ReasonDeregistered})
	}}
}

// mergeObjects adds the objects and instances of b to a: every Profile ID
// and the payload together make up the client's list (PROF-07). b is
// never aliased, so cached profile lists stay intact.
func mergeObjects(a, b []link.Object) []link.Object {
	for _, o := range b {
		i := slices.IndexFunc(a, func(x link.Object) bool { return x.ID == o.ID })
		if i < 0 {
			a = append(a, link.Object{ID: o.ID, Version: o.Version, Instances: slices.Clone(o.Instances)})
			continue
		}
		for _, iid := range o.Instances {
			if !slices.Contains(a[i].Instances, iid) {
				a[i].Instances = append(slices.Clip(a[i].Instances), iid)
			}
		}
		if a[i].Version == "" {
			a[i].Version = o.Version
		}
	}
	return a
}

// versionParam returns the raw lwm2m= value, "" if absent.
func versionParam(qs []string) string {
	for _, q := range qs {
		if v, ok := strings.CutPrefix(q, "lwm2m="); ok {
			return v
		}
	}
	return ""
}
