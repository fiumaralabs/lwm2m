package coap

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"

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

func wrapNotification(m *pool.Message) {
	if !m.HasOption(message.OSCORE) {
		takeBlock(m, message.Block2) // completeNotification fetches the rest
	}
	m.SetContext(context.WithValue(m.Context(), notificationKey{}, m.Code()))
	m.SetCode(codes.POST)
}

func unwrapNotification(m *pool.Message) {
	if code, ok := m.Context().Value(notificationKey{}).(codes.Code); ok {
		m.SetCode(code)
	}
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
// so unlike a small notification it is lost if it cannot be stored.
// The outer block-wise transfer of an OSCORE notification is not supported.
func (b *Binding) completeNotification(w mux.ResponseWriter, m *mux.Message) bool {
	cc, udp := w.Conn().(*client.Conn)
	opt, ok := takenBlock(m.Message)
	if !udp || !ok || !isResponseCode(m.Code()) {
		return false
	}
	szx, num, more, err := blockwise.DecodeBlockOption(opt)
	if err == nil && num == 0 && !more {
		return false
	}
	msg, msgErr := FromPool(m.Message)
	if err != nil || msgErr != nil || num != 0 || int64(len(msg.Payload)) != szx.Size() {
		return true // malformed: ignored
	}
	etag, _ := m.ETag()
	etag = bytes.Clone(etag)
	b.defer_(cc, func() { // after the ACK
		b.handlers.Add(1) // processUDP, which runs this, holds one
		if !cc.GoReceivedMessageHandler(func() {
			defer b.handlers.Done()
			if err := b.fetchRest(cc, msg, etag, szx); err != nil {
				log.Printf("coap: %v: notification dropped: %v", cc.RemoteAddr(), err)
				return
			}
			if err := b.srv.AcceptNotification(b.peerOf(cc), msg); err != nil {
				log.Printf("coap: %v: notification not stored: %v", cc.RemoteAddr(), err)
			}
		}) {
			b.handlers.Done()
		}
	})
	return true
}

var errSuperseded = errors.New("the representation changed during its transfer")

// fetchRest appends blocks 1 and up to the payload of msg. Each request is
// the observation's without Observe and with a token of its own.
func (b *Binding) fetchRest(cc *client.Conn, msg *server.Message, etag []byte, szx blockwise.SZX) error {
	k, self := observeKey{cc, string(msg.Token)}, new(int)
	b.fetching.Store(k, self) // ends the transfer of an older notification
	defer b.fetching.CompareAndDelete(k, self)
	for num, more := int64(1), true; more; num++ {
		if cur, _ := b.fetching.Load(k); cur != self {
			return errSuperseded
		}
		req, err := b.srv.ObservationRequest(msg.Token)
		if err != nil {
			return err
		}
		var part []byte
		if part, more, err = b.fetchBlock(cc, req, etag, szx, num); err != nil {
			return fmt.Errorf("block %d: %w", num, err)
		}
		if uint64(len(msg.Payload)+len(part)) > b.block1.limit() {
			return errors.New("too large")
		}
		msg.Payload = append(msg.Payload, part...)
	}
	return nil
}

func (b *Binding) fetchBlock(cc *client.Conn, req *server.Message, etag []byte, szx blockwise.SZX, num int64) (part []byte, more bool, err error) {
	if req.Token, err = message.GetToken(); err != nil {
		return nil, false, err
	}
	opt, err := blockwise.EncodeBlockOption(szx, num, false)
	if err != nil {
		return nil, false, err
	}
	ctx, cancel := context.WithTimeout(cc.Context(), b.requestTimeout())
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
	gotSZX, gotNum, more, err := blockwise.DecodeBlockOption(got)
	if err != nil {
		return nil, false, err
	}
	if part, err = res.ReadBody(); err != nil {
		return nil, false, err
	}
	if gotSZX != szx || gotNum != num || more && int64(len(part)) != szx.Size() {
		return nil, false, errors.New("response has another block")
	}
	if tag, _ := res.ETag(); !bytes.Equal(tag, etag) {
		return nil, false, errSuperseded
	}
	return part, more, nil
}
