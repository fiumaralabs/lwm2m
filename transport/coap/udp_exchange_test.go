package coap

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/server"
	"github.com/plgd-dev/go-coap/v3/message"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

// Requests to a device, seen from the device (RFC 7252 §4.2, §4.7, §5.2.2).

// ack is a piggybacked 2.05 response to req.
func ack(req message.Message, value string) message.Message {
	return message.Message{Type: message.Acknowledgement, Code: codes.Content, MessageID: req.MessageID, Token: req.Token, Payload: []byte(value)}
}

// silent fails if p receives anything within d.
func (p *rawPeer) silent(d time.Duration) {
	p.t.Helper()
	if m, ok := p.recv(d); ok {
		p.t.Errorf("got %v, want nothing", m)
	}
}

// separate is an answer with a separate response.
type separate struct {
	name   string
	before bool // the empty ACK is sent first
	after  bool // or last; neither: it is lost
	copies int  // of the response
}

// separateResponses answers one Read as each of the cases says. Each copy of
// a response, sent after the ACK of the one before, must be acknowledged, and
// no request may be sent again.
func separateResponses(t *testing.T, cases ...separate) {
	overUDPAndDTLS(t, 20*time.Second, func(t *testing.T, h *harness, d *rawPeer) {
		for _, tc := range cases {
			done := h.readAsync("raw")
			req := d.mustRecv("Read request")
			empty := message.Message{Type: message.Acknowledgement, Code: codes.Empty, MessageID: req.MessageID}
			if tc.before {
				d.send(empty)
			}
			d.mid++
			resp := message.Message{Type: message.Confirmable, Code: codes.Content, MessageID: d.mid, Token: req.Token, Payload: []byte("x")}
			for i := range tc.copies {
				d.send(resp)
				if i == 0 && tc.after {
					d.send(empty)
				}
				if m := d.mustRecv("ACK of the response"); m.Type != message.Acknowledgement || m.Code != codes.Empty || m.MessageID != d.mid {
					t.Fatalf("%s: got %v, want the ACK of %d", tc.name, m, d.mid)
				}
			}
			if err := <-done; err != nil {
				t.Errorf("%s: %v", tc.name, err)
			}
		}
		d.silent(3500 * time.Millisecond) // the first retransmission comes within 3 s
	})
}

// A separate response completes the request also when it comes before the ACK
// of the request, and when it is sent twice.
//
// Proves: COAP-09
func TestSeparateResponseOrder(t *testing.T) {
	t.Parallel()
	separateResponses(t,
		separate{name: "ACK first", before: true, copies: 1},
		separate{name: "response before ACK", after: true, copies: 1},
		separate{name: "response twice", before: true, copies: 2},
		separate{name: "response before ACK, twice", after: true, copies: 2})
}

const issueLostACK = "https://github.com/fiumaralabs/lwm2m/issues/1008: a response does not complete a request without an ACK"

// A separate response shows that the request arrived, so it completes the
// request when the ACK is lost (RFC 7252 §4.2, §5.2.2).
func TestSeparateResponseWithoutACK(t *testing.T) {
	t.Skip(issueLostACK)
	separateResponses(t, separate{name: "ACK lost", copies: 1}, separate{name: "response twice, ACK lost", copies: 2})
}

// A notification can overtake the response to its Observe request. It then
// completes the request, and the next one is a notification.
func TestNotificationBeforeObserveResponse(t *testing.T) {
	t.Parallel()
	notificationBeforeResponse(t, true)
}

// As TestNotificationBeforeObserveResponse, but the response is lost.
func TestNotificationInsteadOfObserveResponse(t *testing.T) {
	t.Skip(issueLostACK)
	notificationBeforeResponse(t, false)
}

func notificationBeforeResponse(t *testing.T, response bool) {
	overUDPAndDTLS(t, 20*time.Second, func(t *testing.T, h *harness, d *rawPeer) {
		type result struct {
			ob  *server.Observation
			err error
		}
		done := make(chan result, 1)
		go func() {
			ob, _, err := h.srv.Observe(h.ctx, "raw", p("/3/0/0"), server.ObserveOptions{})
			done <- result{ob, err}
		}()
		req := d.mustRecv("Observe request")
		d.notify(req.Token, 2, "early", false)
		d.acked()
		if response {
			d.send(notify(message.Acknowledgement, req.Token, req.MessageID, 1, "late"))
		}
		r := <-done
		if r.err != nil {
			t.Fatal(r.err)
		}
		d.notify(req.Token, 3, "next", false)
		d.acked()
		d.settle()
		h.wantDelivered(r.ob, "next")
		d.silent(3500 * time.Millisecond)
	})
}

// A device that never answers gets the request five times, each timeout twice
// the one before, and then the request fails with an error the callers
// recognise as a timeout. This takes up to 93 s.
//
// Proves: COAP-01
func TestSilentDeviceTimesOut(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("waits for the full retransmission time of RFC 7252")
	}
	overUDPAndDTLS(t, 110*time.Second, func(t *testing.T, h *harness, d *rawPeer) {
		start := time.Now()
		done := h.readAsync("raw")
		first := d.mustRecv("Read request")
		last, want := time.Now(), time.Duration(0)
		for i := range 4 {
			m, ok := d.recv(26 * time.Second)
			if !ok || m.MessageID != first.MessageID {
				t.Fatalf("retransmission %d: got %v (%v)", i+1, m, ok)
			}
			gap := time.Since(last)
			last = time.Now()
			if i == 0 && (gap < 1900*time.Millisecond || gap > 3500*time.Millisecond) {
				t.Errorf("first retransmission after %v, want 2-3 s", gap)
			}
			if diff := gap - want; i > 0 && (diff < -time.Second || diff > time.Second) {
				t.Errorf("retransmission %d after %v, want about %v", i+1, gap, want)
			}
			want = 2 * gap
		}
		if m, ok := d.recv(want + 2*time.Second); ok {
			t.Errorf("a sixth transmission: %v", m)
		}
		select {
		case err := <-done:
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("got %v, want an error that is context.DeadlineExceeded", err)
			}
		case <-time.After(time.Second):
			t.Errorf("still waiting %v after the first transmission", time.Since(start))
		}
	})
}

// A device gets one request at a time, also without queue mode.
//
// Proves: COAP-08
func TestOneRequestInFlight(t *testing.T) {
	t.Parallel()
	overUDPAndDTLS(t, 20*time.Second, func(t *testing.T, h *harness, d *rawPeer) {
		const n = 4
		var done [n]<-chan error
		for i := range done {
			done[i] = h.readAsync("raw")
		}
		seen := map[string]bool{}
		for i := range n {
			req := d.mustRecv("Read request")
			if seen[string(req.Token)] {
				t.Fatalf("request %v was answered already", req)
			}
			seen[string(req.Token)] = true
			if i == 0 {
				d.silent(time.Second) // a retransmission comes after 2 s
			} else {
				d.silent(50 * time.Millisecond)
			}
			d.send(ack(req, "x"))
		}
		for i := range done {
			if err := <-done[i]; err != nil {
				t.Error(err)
			}
		}
	})
}

// A caller that gives up frees the device for the next request at once. The
// device stays registered and reachable, and a late answer does no harm.
func TestCancelledReadFreesDevice(t *testing.T) {
	t.Parallel()
	overUDPAndDTLS(t, 20*time.Second, func(t *testing.T, h *harness, d *rawPeer) {
		var cancelled []message.Message
		for i := range 20 {
			ctx, cancel := context.WithCancel(h.ctx)
			done := make(chan error, 1)
			go func() {
				_, err := h.srv.Read(ctx, "raw", p("/3/0/0"), server.ReadOptions{})
				done <- err
			}()
			start := time.Now()
			req := d.mustRecv("Read request")
			if wait := time.Since(start); wait > time.Second {
				t.Errorf("request %d sent after %v", i, wait)
			}
			cancel()
			if err := <-done; !errors.Is(err, context.Canceled) {
				t.Fatalf("cancelled Read: %v", err)
			}
			cancelled = append(cancelled, req)
		}
		d.silent(3500 * time.Millisecond) // no retransmission of a cancelled request
		for _, req := range cancelled {
			d.send(ack(req, "late"))
		}
		done := h.readAsync("raw")
		d.send(ack(d.mustRecv("Read request"), "x"))
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
}

// Notifications that are lost, duplicated and reordered on the way: each is
// acknowledged, none is delivered twice or after a newer one, and the newest
// value arrives.
//
// Proves: OBS-04
func TestNotificationsOverLossyNetwork(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	px := h.through(t)
	d := h.rawPeer(t, "raw", false)
	d.register("raw")
	ob, tok := d.observe(h, "/3/0/0", 1)
	px.inject(faults{loss: 0.2, dup: 0.2, reorder: 0.5, maxDelay: 30 * time.Millisecond})

	const n, batch = 96, 8 // a batch fits in the server's queue for the device
	for seq := 2; seq < 2+n; seq += batch {
		unacked := map[int32]message.Message{}
		for i := range batch {
			m := d.notification(tok, uint32(seq+i), strconv.Itoa(seq+i), false)
			unacked[m.MessageID] = m
		}
		for range 50 {
			for mid := d.mid - batch + 1; mid <= d.mid; mid++ {
				if m, ok := unacked[mid]; ok {
					d.send(m)
				}
			}
			for len(unacked) > 0 {
				m, ok := d.recv(100 * time.Millisecond)
				if !ok {
					break
				}
				if m.Type != message.Acknowledgement || m.Code != codes.Empty {
					t.Fatalf("got %v, want an ACK", m)
				}
				delete(unacked, m.MessageID)
			}
			if len(unacked) == 0 {
				break
			}
		}
		if len(unacked) > 0 {
			t.Fatalf("%d notifications are not acknowledged", len(unacked))
		}
	}
	d.exchange(d.request(codes.GET, "nothing", nil))

	h.ev.mu.Lock()
	defer h.ev.mu.Unlock()
	last, delivered := 1, 0
	for _, e := range h.ev.l {
		if e, ok := e.(server.Notification); ok && e.Observation.ID == ob.ID {
			v, err := strconv.Atoi(string(e.Response.Payload))
			if err != nil || v <= last {
				t.Errorf("value %q delivered after %d", e.Response.Payload, last)
			}
			last = v
			delivered++
		}
	}
	if last != 1+n {
		t.Errorf("last value %d, want %d", last, 1+n)
	}
	if delivered == n {
		t.Error("no notification was overtaken, so this test shows nothing about order")
	}
}
