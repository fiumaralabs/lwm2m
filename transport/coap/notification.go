package coap

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/fiumaralabs/lwm2m/internal/coapdo"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/plgd-dev/go-coap/v3/message"
	"github.com/plgd-dev/go-coap/v3/message/codes"
	"github.com/plgd-dev/go-coap/v3/message/pool"
	"github.com/plgd-dev/go-coap/v3/mux"
	"github.com/plgd-dev/go-coap/v3/net/blockwise"
	"github.com/plgd-dev/go-coap/v3/udp/client"
)

// Observations live in the core, which can restore them after a restart, so
// go-coap does not know their tokens. Since v3.9 it answers a response it
// cannot match with Reset and no longer passes it to the server's handler,
// and a server cannot set client.Config.UnmatchedResponseHandler. So a
// notification travels through go-coap as a request: that keeps its
// duplicate detection and its cached ACK (RFC 7252 §4.5), and reaches
// Binding.whole, which restores the message.

type notificationKey struct{}

type receivedNotification struct {
	code    codes.Code
	arrived time.Time
}

func wrapNotification(m *pool.Message, arrived time.Time) {
	if !m.HasOption(message.OSCORE) {
		takeBlock(m, message.Block2) // completeNotification fetches the rest
	}
	m.SetContext(context.WithValue(m.Context(), notificationKey{}, receivedNotification{m.Code(), arrived}))
	m.SetCode(codes.POST)
}

func unwrapNotification(m *pool.Message) {
	if n, ok := m.Context().Value(notificationKey{}).(receivedNotification); ok {
		m.SetCode(n.code)
	}
}

// arrivedAt is when a notification arrived, or zero for another message.
func arrivedAt(m *pool.Message) time.Time {
	n, _ := m.Context().Value(notificationKey{}).(receivedNotification)
	return n.arrived
}

type observeKey struct {
	cc    mux.Conn
	token string
}

// do sends a request. An Observe request is noted until its response
// arrives, because that response has the token of the notifications.
func (b *Binding) do(cc mux.Conn, m *pool.Message) (*pool.Message, error) {
	if o, err := m.Observe(); err == nil && o == 0 {
		k := observeKey{cc, string(m.Token())}
		b.observing.Store(k, nil)
		defer b.observing.Delete(k)
	}
	return coapdo.Do(cc, m)
}

// observedOverUDP reports whether a notification with token may come over plain
// UDP: its observation is NoSec, or has OSCORE without DTLS.
func (b *Binding) observedOverUDP(token []byte) bool {
	id, ok := b.srv.ObservationIdentity(token)
	return ok && (!id.Secure() || id.Mode == server.ModeOSCORE)
}

// refusesNotification reports whether m is a notification to answer with
// Reset: its observation is unknown, or has other security than m (#998).
// An error notification has no Observe option, so one with an unknown token is
// left to go-coap, which knows the requests.
//
// An unprotected notification for an OSCORE observation gets no Reset, since
// that would let a forged one end the observation at the device: OSCORE.guard
// drops it (RFC 8613 §8.4).
func (b *Binding) refusesNotification(m *pool.Message, cc *client.Conn) bool {
	if !isResponseCode(m.Code()) || len(m.Token()) == 0 || m.Type() != message.Confirmable && m.Type() != message.NonConfirmable {
		return false
	}
	want, ok := b.srv.ObservationIdentity(m.Token())
	if !ok {
		return m.HasOption(message.Observe)
	}
	got := IdentityOf(cc.NetConn(), cc.RemoteAddr())
	if want.Mode == server.ModeOSCORE {
		return got.Secure() // OSCORE without DTLS
	}
	return !want.SameSecurity(got)
}

// isNotification reports whether a received message is a notification of an
// observation the core knows, and not the response to its Observe request,
// which go-coap must get. An error notification has no Observe option
// (RFC 7641 §3.2).
func (b *Binding) isNotification(m *pool.Message, cc mux.Conn) bool {
	if !isResponseCode(m.Code()) || !b.srv.KnownObservation(m.Token()) {
		return false
	}
	k := observeKey{cc, string(m.Token())}
	if m.Type() == message.Acknowledgement {
		if m.MatchedByMessageID() && endsObserveRequest(m) {
			b.observing.Delete(k)
		}
		return false
	}
	if _, waiting := b.observing.Load(k); !waiting {
		return true
	}
	if endsObserveRequest(m) {
		b.observing.Delete(k)
	}
	return false
}

// endsObserveRequest reports whether the next message with the token of m is
// a notification. More of the exchange follows 2.31 Continue, and a block of
// a response that did not start an observation.
func endsObserveRequest(m *pool.Message) bool {
	if m.Code() == codes.Continue {
		return false
	}
	v, err := m.GetOptionUint32(message.Block2)
	if err != nil || m.HasOption(message.Observe) {
		return true
	}
	_, _, more, err := blockwise.DecodeBlockOption(v)
	return err != nil || !more
}

// completeNotification handles a notification that is the first block of a
// larger representation (RFC 7959 §2.6) and reports whether m was one. It is
// acknowledged now, because the client may not answer requests before that;
// so unlike a small notification it is lost if it cannot be fetched or stored.
// The block-wise transfer of an OSCORE notification is not supported.
func (b *Binding) completeNotification(w mux.ResponseWriter, m *mux.Message) bool {
	cc, udp := w.Conn().(*client.Conn)
	if !udp || !isResponseCode(m.Code()) || m.HasOption(message.OSCORE) {
		return false
	}
	if o := b.oscore.Load(); o != nil && o.guard(true, m.Token(), m.Options()) != 0 {
		return false // unprotected, for an OSCORE observation: serveCoAP drops it
	}
	var seq *uint32
	if v, err := m.Observe(); err == nil {
		seq = &v
	}
	opt, ok := takenBlock(m.Message)
	szx, num, more, err := blockwise.DecodeBlockOption(opt)
	if !ok || err == nil && num == 0 && !more {
		b.arrived(m.Token(), seq, arrivedAt(m.Message), nil) // the core checks its order
		return false
	}
	msg, msgErr := FromPool(m.Message)
	if err != nil || msgErr != nil || num != 0 || int64(len(msg.Payload)) != szx.Size() {
		return true // malformed: ignored
	}
	msg.Received = arrivedAt(m.Message)
	etag, _ := m.ETag()
	t := &transfer{cc: cc, msg: msg, etag: bytes.Clone(etag), szx: szx}
	if b.arrived(msg.Token, seq, msg.Received, t) {
		b.defer_(cc, func() { b.start(t) }) // after the ACK
	}
	return true
}

// runTransfer completes and delivers the notification of t, unless a newer
// one arrives or the observation ends first.
func (b *Binding) runTransfer(t *transfer) {
	err := b.fetchRest(t)
	switch {
	case !b.transfers.finish(t), !b.srv.KnownObservation(t.msg.Token):
	case err != nil:
		log.Printf("coap: %v: notification dropped: %v", t.cc.RemoteAddr(), err)
	default:
		if err := b.srv.AcceptNotification(b.peerOf(t.cc), t.msg); err != nil {
			log.Printf("coap: %v: notification not stored: %v", t.cc.RemoteAddr(), err)
		}
	}
}

// fetchRest appends blocks 1 and up to the payload of t.msg. Each request is
// the observation's without Observe and with a token of its own.
func (b *Binding) fetchRest(t *transfer) error {
	for more := true; more; {
		req, err := b.srv.ObservationRequest(t.msg.Token)
		if err != nil {
			return err
		}
		var part []byte
		if part, more, err = b.fetchBlock(t, req); err != nil {
			return fmt.Errorf("after %d bytes: %w", len(t.msg.Payload), err)
		}
		if uint64(len(t.msg.Payload)+len(part)) > b.block1.limit() {
			return errors.New("too large")
		}
		t.msg.Payload = append(t.msg.Payload, part...)
	}
	return nil
}

// fetchBlock requests the block that follows the payload of t.msg.
func (b *Binding) fetchBlock(t *transfer, req *server.Message) (part []byte, more bool, err error) {
	cc, offset := t.cc, int64(len(t.msg.Payload)) // a multiple of the block size
	if req.Token, err = message.GetToken(); err != nil {
		return nil, false, err
	}
	opt, err := blockwise.EncodeBlockOption(t.szx, offset/t.szx.Size(), false)
	if err != nil {
		return nil, false, err
	}
	ctx, cancel := context.WithTimeout(t.ctx, b.requestTimeout())
	defer cancel()
	m := cc.AcquireMessage(ctx) // not released, as in Exchange
	if err := toPool(m, req); err != nil {
		return nil, false, err
	}
	m.SetType(message.Confirmable)
	m.SetOptionUint32(message.Block2, opt)
	// processUDP takes Block2 off the response, so that go-coap does not try
	// to reassemble a transfer that starts at block 1.
	k := observeKey{cc, string(req.Token)}
	b.blockReqs.Store(k, nil)
	defer b.blockReqs.Delete(k)
	res, err := b.do(cc, m)
	if err != nil {
		return nil, false, err
	}
	defer cc.ReleaseMessage(res)
	if res.Code() != codes.Content {
		return nil, false, fmt.Errorf("response %v", res.Code())
	}
	got, ok := takenBlock(res)
	if !ok {
		return nil, false, errors.New("response without Block2")
	}
	szx, num, more, err := blockwise.DecodeBlockOption(got)
	if err != nil {
		return nil, false, err
	}
	if part, err = res.ReadBody(); err != nil {
		return nil, false, err
	}
	// The client may choose a smaller size, which the next requests then use
	// (RFC 7959 §2.4). Its block numbers count in that size.
	if szx > t.szx || num*szx.Size() != offset || more && int64(len(part)) != szx.Size() {
		return nil, false, errors.New("response has another block")
	}
	if tag, _ := res.ETag(); !bytes.Equal(tag, t.etag) {
		return nil, false, errors.New("the representation changed during its transfer")
	}
	t.szx = szx
	return part, more, nil
}
