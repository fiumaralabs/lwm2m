package coap

import (
	"bytes"
	"fmt"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/plgd-dev/go-coap/v3/message"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

// Duplicate detection of requests that fit in one datagram (RFC 7252 §4.5).
// An Update or Send that is processed twice gives two events, because no
// receipt store hides it here. A repeated Register is also recognised by the
// core, so for that one the reply is the stricter check.

// sendRequest is a Send of value for /3/0/9.
func (p *rawPeer) sendRequest(typ message.Type, value int) message.Message {
	m := p.request(codes.POST, "dp", fmt.Appendf(nil, `[{"n":"/3/0/9","v":%d}]`, value),
		uintOption(message.ContentFormat, uint32(lwm2m.FormatSenMLJSON)))
	m.Type = typ
	return m
}

// answers reports whether r is the reply to request m: the ACK of a CON, or a
// response with the token of a NON.
func answers(r, m message.Message) bool {
	if m.Type == message.Confirmable {
		return r.Type == message.Acknowledgement && r.MessageID == m.MessageID
	}
	return isResponseCode(r.Code) && bytes.Equal(r.Token, m.Token)
}

// reply waits up to d for the reply to m and skips other messages.
func (p *rawPeer) reply(m message.Message, d time.Duration) (message.Message, bool) {
	p.t.Helper()
	for end := time.Now().Add(d); ; {
		r, ok := p.recv(time.Until(end))
		if !ok || answers(r, m) {
			return r, ok
		}
	}
}

// exchange sends m again and again until it is answered.
func (p *rawPeer) exchange(m message.Message) message.Message {
	p.t.Helper()
	for range 50 {
		p.send(m)
		if r, ok := p.reply(m, 100*time.Millisecond); ok {
			return r
		}
	}
	p.t.Fatalf("no reply to %v", m)
	return message.Message{}
}

// settle returns once the server is done with everything p sent before: it
// handles the messages of a device in order, each with its follow-up actions.
func (p *rawPeer) settle() {
	p.t.Helper()
	m := p.request(codes.GET, "nothing", nil)
	p.send(m)
	if _, ok := p.reply(m, 3*time.Second); !ok {
		p.t.Fatal("the server does not answer any more")
	}
}

// effects counts the registrations, updates and values sent so far.
func (h *harness) effects() map[string]int {
	h.ev.mu.Lock()
	defer h.ev.mu.Unlock()
	n := map[string]int{}
	for _, e := range h.ev.l {
		switch e := e.(type) {
		case server.Registered:
			n["register"]++
		case server.Updated:
			n["update"]++
		case server.SendReceived:
			n["send"]++
			n[fmt.Sprint("value ", e.Nodes[0].Value.Int)]++
		}
	}
	return n
}

func sameReply(a, b message.Message) bool {
	la, _ := a.Options.LocationPath()
	lb, _ := b.Options.LocationPath()
	return a.Type == b.Type && a.Code == b.Code && a.MessageID == b.MessageID && la == lb &&
		bytes.Equal(a.Token, b.Token) && bytes.Equal(a.Payload, b.Payload)
}

// A repeated request takes effect once. A repeated CON gets the original
// reply; what a repeated NON gets is not specified.
//
// Proves: COAP-07
func TestRepeatedRequestHasOneEffect(t *testing.T) {
	overUDPAndDTLS(t, 5*time.Second, func(t *testing.T, h *harness, d *rawPeer) {
		for _, typ := range []message.Type{message.Confirmable, message.NonConfirmable} {
			for _, tc := range []struct {
				op      string
				code    codes.Code
				request func() message.Message
			}{
				{"register", codes.Created, func() message.Message {
					return d.request(codes.POST, "rd", []byte("</3/0>"), registerQuery("raw")...)
				}},
				{"update", codes.Changed, func() message.Message {
					return d.request(codes.POST, "rd/"+mustReg(t, h, "raw").ID, nil)
				}},
				{"send", codes.Changed, func() message.Message { return d.sendRequest(typ, 1) }},
			} {
				d.settle()
				before := h.effects()[tc.op]
				req := tc.request()
				req.Type = typ
				d.send(req)
				orig, ok := d.reply(req, 3*time.Second)
				if !ok || orig.Code != tc.code {
					t.Fatalf("%v %s: reply %v, want %v", typ, tc.op, orig, tc.code)
				}
				for range 2 {
					d.send(req)
					if typ == message.Confirmable {
						if dup, ok := d.reply(req, 3*time.Second); !ok || !sameReply(orig, dup) {
							t.Errorf("repeated %s: reply %v, want %v", tc.op, dup, orig)
						}
					}
					d.settle() // a copy also arrives after a newer message
				}
				if got := h.effects()[tc.op] - before; got != 1 {
					t.Errorf("%v %s sent three times took effect %d times", typ, tc.op, got)
				}
			}
		}
	})
}

// heldStore holds up Updates.
type heldStore struct {
	server.Store
	*hold
}

func (s heldStore) Update(r *server.Registration) bool {
	s.wait()
	return s.Store.Update(r)
}

// Copies that arrive while the original is still being handled have no effect
// of their own, and every reply is that of the original. The request is an
// Update, because the core itself recognises a repeated Register, and it is
// held in the store, which is before its reply exists.
//
// Proves: COAP-07
func TestDuplicateWhileHandlerRuns(t *testing.T) {
	t.Parallel()
	held := newHold()
	defer held.open()
	h := newHarness(t, func(c *server.Config) { c.Store = heldStore{server.NewMemoryStore(), held} })
	d := h.rawPeer(t, "raw", false)
	d.register("raw")
	req := d.request(codes.POST, "rd/"+mustReg(t, h, "raw").ID, nil)
	d.send(req)
	held.waiting(t, 1)
	for range 3 {
		d.send(req)
	}
	if m, ok := d.recv(200 * time.Millisecond); ok {
		t.Errorf("reply %v while the request is being handled", m)
	}
	held.open()
	orig, ok := d.reply(req, 3*time.Second)
	if !ok || orig.Code != codes.Changed {
		t.Fatalf("reply %v, want 2.04", orig)
	}
	for {
		m, ok := d.recv(200 * time.Millisecond)
		if !ok {
			break
		}
		if !sameReply(orig, m) {
			t.Errorf("another reply %v, want %v", m, orig)
		}
	}
	d.settle()
	if got := h.effects()["update"]; got != 1 || len(held.entered) != 0 {
		t.Errorf("%d updates and %d more store calls, want 1 and 0", got, len(held.entered))
	}
}

// CONs dropped because the device's queue was full leave no trace: sent
// again, each is processed and answered. The device stays connected.
//
// Proves: COAP-07
func TestRequestsDroppedOnFullQueue(t *testing.T) {
	t.Parallel()
	overflowQueue(t)
}

// The server can still ask such a device something.
func TestReadAfterFullQueue(t *testing.T) {
	t.Parallel()
	h, d := overflowQueue(t)
	h.mustAnswer(t, d)
}

// overflowQueue has a device send more Sends than its queue holds, and the
// dropped ones again.
func overflowQueue(t *testing.T) (*harness, *rawPeer) {
	t.Helper()
	held := newHold()
	defer held.open()
	h := newHarness(t, func(c *server.Config) {
		c.OnSendPersist = func(server.SendReceived) error { held.wait(); return nil }
	})
	d := h.rawPeer(t, "raw", false)
	d.register("raw")
	const n = 40
	reqs := map[int32]message.Message{}
	send := func(value int) {
		m := d.sendRequest(message.Confirmable, value)
		reqs[m.MessageID] = m
		d.send(m)
	}
	send(0)
	held.waiting(t, 1)
	for i := 1; i <= n; i++ {
		send(i)
	}
	time.Sleep(100 * time.Millisecond) // until the server has read them all
	held.open()
	for {
		m, ok := d.recv(300 * time.Millisecond)
		if !ok {
			break
		}
		if m.Code != codes.Changed {
			t.Fatalf("reply %v, want 2.04", m)
		}
		delete(reqs, m.MessageID)
	}
	if len(reqs) == 0 {
		t.Fatal("nothing was dropped, so this test shows nothing")
	}
	t.Logf("%d of %d dropped", len(reqs), n)
	for _, m := range reqs {
		if r := d.exchange(m); r.Code != codes.Changed {
			t.Errorf("reply %v to a repeated Send, want 2.04", r)
		}
	}
	d.settle()
	got := h.effects()
	for i := 0; i <= n; i++ {
		if c := got[fmt.Sprint("value ", i)]; c != 1 {
			t.Errorf("value %d took effect %d times", i, c)
		}
	}
	if transportConn(t, h, "raw").Context().Err() != nil {
		t.Error("the connection of the device was closed")
	}
	return h, d
}

// A late copy has no effect either, also when many newer messages came in
// between: 40 is more than a device needs replies for, 1,100 more than the
// 1,024 replies go-coap keeps.
//
// Proves: COAP-07
func TestLateDuplicateHasNoEffect(t *testing.T) {
	overUDPAndDTLS(t, 5*time.Second, func(t *testing.T, h *harness, d *rawPeer) {
		value := 0
		for _, typ := range []message.Type{message.Confirmable, message.NonConfirmable} {
			for _, newer := range []int{40, 1100} {
				value++
				late := d.sendRequest(typ, value)
				d.exchange(late)
				for range newer {
					d.exchange(d.sendRequest(typ, 0))
				}
				d.send(late)
				d.settle()
				if got := h.effects()[fmt.Sprint("value ", value)]; got != 1 {
					t.Errorf("%v repeated after %d newer ones took effect %d times", typ, newer, got)
				}
			}
		}
	})
}

// With 20% of the datagrams lost and 20% duplicated in each direction, and
// some reordered, each request of a device that retransmits takes effect once
// and is always answered with the same reply.
//
// Proves: COAP-07
func TestRequestsOverLossyNetwork(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	px, d := h.through(t, "raw")
	px.inject(faults{loss: 0.2, dup: 0.2, reorder: 0.2, maxDelay: 30 * time.Millisecond})

	reg := d.exchange(d.request(codes.POST, "rd", []byte("</3/0>"), registerQuery("raw")...))
	if reg.Code != codes.Created {
		t.Fatalf("register: %v", reg)
	}
	const n = 50
	for i := range n {
		if r := d.exchange(d.request(codes.POST, "rd/"+mustReg(t, h, "raw").ID, nil)); r.Code != codes.Changed {
			t.Fatalf("update: %v", r)
		}
		if r := d.exchange(d.sendRequest(message.Confirmable, i)); r.Code != codes.Changed {
			t.Fatalf("send: %v", r)
		}
	}
	time.Sleep(100 * time.Millisecond) // copies that are still on their way
	d.exchange(d.request(codes.GET, "nothing", nil))

	got := h.effects()
	if got["register"] != 1 || got["update"] != n || got["send"] != n {
		t.Errorf("%d registrations, %d updates, %d sends; want 1, %d, %d", got["register"], got["update"], got["send"], n, n)
	}
	for i := range n {
		if c := got[fmt.Sprint("value ", i)]; c != 1 {
			t.Errorf("value %d took effect %d times", i, c)
		}
	}
	replies, repeated := map[int32]message.Message{}, 0
	for _, dg := range px.since(0) {
		if dg.up {
			continue
		}
		m := decode(t, dg.data)
		if first, ok := replies[m.MessageID]; !ok {
			replies[m.MessageID] = m
		} else if repeated++; !sameReply(first, m) {
			t.Errorf("replies %v and %v to one request", first, m)
		}
	}
	if repeated == 0 {
		t.Error("no request was repeated, so this test shows nothing")
	}
}
