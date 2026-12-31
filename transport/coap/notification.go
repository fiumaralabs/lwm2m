package coap

import (
	"context"
	"log"

	"github.com/plgd-dev/go-coap/v3/message"
	"github.com/plgd-dev/go-coap/v3/message/codes"
	"github.com/plgd-dev/go-coap/v3/message/pool"
	"github.com/plgd-dev/go-coap/v3/mux"
	"github.com/plgd-dev/go-coap/v3/net/blockwise"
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
		takeBlock(m, message.Block2) // see dropPartial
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
	return cc.Do(m)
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

// dropPartial reports whether m is one block of a larger notification. It is
// acknowledged but not delivered: fetching the rest (RFC 7959 §2.6) is not
// implemented (#982).
func dropPartial(m *mux.Message) bool {
	opt, ok := takenBlock(m.Message)
	if !ok || !isResponseCode(m.Code()) {
		return false
	}
	_, num, more, err := blockwise.DecodeBlockOption(opt)
	if err == nil && num == 0 && !more {
		return false
	}
	log.Print("coap: notification larger than one block dropped")
	return true
}
