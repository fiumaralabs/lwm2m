package coap

import (
	"bytes"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/plgd-dev/go-coap/v3/message"
	"github.com/plgd-dev/go-coap/v3/message/codes"
	"github.com/plgd-dev/go-coap/v3/net/blockwise"
)

// These tests reorder, replace and flood notifications larger than one block
// (RFC 7641 §3.4, RFC 7959 §2.6, #982). The device is a plain socket.

// largeBody is a representation of three 512-byte blocks.
func largeBody(c string) string { return strings.Repeat(c, 1500) }

// etagOf is the ETag of body, or none.
func etagOf(body string, use bool) message.Options {
	if !use {
		return nil
	}
	return message.Options{{ID: message.ETag, Value: []byte(body[:1])}}
}

// observe starts an observation of path and answers it with a small value.
func (p *rawPeer) observe(h *harness, path string, seq uint32) (*server.Observation, message.Token) {
	p.t.Helper()
	obs := make(chan *server.Observation, 1)
	go func() {
		ob, _, err := h.srv.Observe(h.ctx, p.ep, lwm2m.MustParsePath(path), server.ObserveOptions{})
		if err != nil {
			p.t.Error(err)
		}
		obs <- ob
	}()
	req := p.mustRecv("Observe request")
	p.send(message.Message{Type: message.Acknowledgement, Code: codes.Content, MessageID: req.MessageID, Token: req.Token,
		Options: message.Options{uintOption(message.Observe, seq), uintOption(message.ContentFormat, 0)}, Payload: []byte("small")})
	ob := <-obs
	if ob == nil {
		p.t.FailNow()
	}
	return ob, req.Token
}

// notify sends body, or its first block, as a CON.
func (p *rawPeer) notify(tok message.Token, seq uint32, body string, etag bool) {
	p.t.Helper()
	p.send(p.notification(tok, seq, body, etag))
}

func (p *rawPeer) notification(tok message.Token, seq uint32, body string, etag bool) message.Message {
	p.mid++
	m := message.Message{Type: message.Confirmable, Code: codes.Content, MessageID: p.mid, Token: tok, Payload: []byte(body)}
	for _, o := range etagOf(body, etag) {
		m.Options = m.Options.Add(o)
	}
	m.Options = m.Options.Add(uintOption(message.Observe, seq))
	m.Options = m.Options.Add(uintOption(message.ContentFormat, 0))
	if len(body) > 512 {
		m.Options = m.Options.Add(blockOption(message.Block2, blockwise.SZX512, 0, true))
		m.Payload = m.Payload[:512]
	}
	return m
}

// acked waits for the ACK of the last notification. No request may come first.
func (p *rawPeer) acked() {
	p.t.Helper()
	if m := p.mustRecv("ACK"); m.Type != message.Acknowledgement || m.MessageID != p.mid {
		p.t.Fatalf("got %v, want the ACK of %d", m, p.mid)
	}
}

// blockRequest returns the next Block2 request, or false after d.
func (p *rawPeer) blockRequest(d time.Duration) (message.Message, blockwise.SZX, int64, bool) {
	p.t.Helper()
	for {
		m, ok := p.recv(d)
		if !ok {
			return m, 0, 0, false
		}
		if v, err := m.Options.GetUint32(message.Block2); err == nil && m.Code == codes.GET {
			szx, num, _, _ := blockwise.DecodeBlockOption(v)
			return m, szx, num, true
		}
	}
}

// answer sends block num of body in reply to req.
func (p *rawPeer) answer(req message.Message, body string, etag bool, szx blockwise.SZX, num int64) {
	p.t.Helper()
	p.send(blockResponse(req, body, etag, szx, num))
}

func blockResponse(req message.Message, body string, etag bool, szx blockwise.SZX, num int64) message.Message {
	from, to := num*szx.Size(), min((num+1)*szx.Size(), int64(len(body)))
	m := message.Message{Type: message.Acknowledgement, Code: codes.Content, MessageID: req.MessageID, Token: req.Token, Payload: []byte(body[from:to])}
	for _, o := range etagOf(body, etag) {
		m.Options = m.Options.Add(o)
	}
	m.Options = m.Options.Add(uintOption(message.ContentFormat, 0))
	m.Options = m.Options.Add(blockOption(message.Block2, szx, num, to < int64(len(body))))
	return m
}

// serve answers Block2 requests with body until none comes for 500 ms, and
// returns how many it answered.
func (p *rawPeer) serve(body string, etag bool) (n int) {
	p.t.Helper()
	for {
		req, szx, num, ok := p.blockRequest(500 * time.Millisecond)
		if !ok {
			return n
		}
		p.answer(req, body, etag, szx, num)
		n++
	}
}

// wantDelivered checks all notifications of ob so far.
func (h *harness) wantDelivered(ob *server.Observation, want ...string) {
	h.t.Helper()
	h.ev.mu.Lock()
	defer h.ev.mu.Unlock()
	var got []string
	for _, e := range h.ev.l {
		if n, ok := e.(server.Notification); ok && n.Observation.ID == ob.ID {
			got = append(got, string(n.Response.Payload))
		}
	}
	if !slices.Equal(got, want) {
		short := func(l []string) (out []string) {
			for _, s := range l {
				var runs []byte
				for i := range s {
					if i%256 == 0 {
						runs = append(runs, s[i])
					}
				}
				out = append(out, string(runs))
			}
			return out
		}
		h.t.Errorf("delivered %q, want %q (one letter per 256 bytes)", short(got), short(want))
	}
}

func withAndWithoutETag(t *testing.T, f func(t *testing.T, h *harness, d *rawPeer, etag bool)) {
	for _, etag := range []bool{false, true} {
		name := "no etag"
		if etag {
			name = "etag"
		}
		t.Run(name, func(t *testing.T) {
			overUDPAndDTLS(t, 5*time.Second, func(t *testing.T, h *harness, d *rawPeer) { f(t, h, d, etag) })
		})
	}
}

// A large notification that arrives after a newer one is ignored: it neither
// ends the newer transfer nor gets blocks of the newer representation.
//
// Proves: COAP-05, OBS-04
func TestOlderLargeNotificationIsIgnored(t *testing.T) {
	withAndWithoutETag(t, func(t *testing.T, h *harness, d *rawPeer, etag bool) {
		ob, tok := d.observe(h, "/3/0/0", 1)
		a, b := largeBody("A"), largeBody("B")
		d.notify(tok, 6, b, etag)
		d.acked()
		req, szx, num, ok := d.blockRequest(time.Second)
		if !ok {
			t.Fatal("no Block2 request")
		}
		d.notify(tok, 5, a, etag) // delayed; the device serves b by now
		d.acked()
		d.answer(req, b, etag, szx, num)
		if n := d.serve(b, etag); n != 1 {
			t.Errorf("%d more blocks requested, want 1", n)
		}
		h.wantDelivered(ob, b)

		d.notify(tok, 4, a, etag)
		if n := d.serve(b, etag); n != 0 {
			t.Errorf("%d blocks requested for an old notification", n)
		}
		h.wantDelivered(ob, b)
	})
}

// A newer notification ends the transfer of an older one at once, also while
// its request is unanswered, and also when the newer one is small.
func TestNewerNotificationEndsTransfer(t *testing.T) {
	withAndWithoutETag(t, func(t *testing.T, h *harness, d *rawPeer, etag bool) {
		ob, tok := d.observe(h, "/3/0/0", 1)
		b, c := largeBody("B"), largeBody("C")
		d.notify(tok, 6, b, etag)
		old, szx, num, ok := d.blockRequest(time.Second)
		if !ok {
			t.Fatal("no Block2 request")
		}
		d.notify(tok, 7, c, etag)
		// Retransmission of the old request starts after 2 s.
		req, _, _, ok := d.blockRequest(time.Second)
		if !ok || bytes.Equal(req.Token, old.Token) {
			t.Fatalf("the newer transfer waits for the older one (%v)", req)
		}
		d.answer(old, b, etag, szx, num)
		d.answer(req, c, etag, szx, num)
		d.serve(c, etag)
		h.wantDelivered(ob, c)

		d.notify(tok, 8, b, etag)
		if old, szx, num, ok = d.blockRequest(time.Second); !ok {
			t.Fatal("no Block2 request")
		}
		d.notify(tok, 9, "tiny", etag)
		d.acked()
		d.answer(old, b, etag, szx, num)
		if n := d.serve(b, etag); n != 0 {
			t.Errorf("%d more blocks requested of the older notification", n)
		}
		h.wantDelivered(ob, c, "tiny")
	})
}

// The order of Observe values wraps around, and after 128 s any value is newer
// (RFC 7641 §3.4).
func TestLargeNotificationFreshness(t *testing.T) {
	overUDPAndDTLS(t, 5*time.Second, func(t *testing.T, h *harness, d *rawPeer) {
		ob, tok := d.observe(h, "/3/0/0", 1<<24-2)
		a, b, c := largeBody("A"), largeBody("B"), largeBody("C")
		d.notify(tok, 1<<24-1, a, false)
		d.serve(a, false)
		d.notify(tok, 3, b, false)
		d.serve(b, false)
		h.wantDelivered(ob, a, b)
		h.clock.Add(127 * time.Second)
		d.notify(tok, 2, c, false)
		d.serve(c, false)
		h.wantDelivered(ob, a, b)
		h.clock.Add(2 * time.Second)
		d.notify(tok, 2, c, false)
		d.serve(c, false)
		h.wantDelivered(ob, a, b, c)
	})
}

// The 128 s of RFC 7641 §3.4 count from the arrival of a notification, also
// when fetching the rest of it takes long.
func TestLargeNotificationFreshnessCountsFromArrival(t *testing.T) {
	overUDPAndDTLS(t, 5*time.Second, func(t *testing.T, h *harness, d *rawPeer) {
		ob, tok := d.observe(h, "/3/0/0", 1)
		a, b := largeBody("A"), largeBody("B")
		d.notify(tok, 100, a, false)
		req, szx, num, ok := d.blockRequest(time.Second)
		if !ok {
			t.Fatal("no Block2 request")
		}
		h.clock.Add(70 * time.Second)
		d.answer(req, a, false, szx, num)
		d.serve(a, false)
		h.wantDelivered(ob, a)
		h.clock.Add(60 * time.Second)
		d.notify(tok, 5, b, false) // the device restarted its count
		d.serve(b, false)
		h.wantDelivered(ob, a, b)
	})
}

// The end of an observation ends its transfer, which frees the device's only
// request slot (NSTART, RFC 7252 §4.7).
func TestEndOfObservationEndsTransfer(t *testing.T) {
	for name, end := range map[string]func(*testing.T, *harness, *rawPeer, *server.Observation){
		"cancel": func(t *testing.T, h *harness, _ *rawPeer, ob *server.Observation) {
			if _, err := h.srv.CancelObservation(h.ctx, ob, false); err != nil {
				t.Fatal(err)
			}
		},
		"deregister": func(t *testing.T, h *harness, d *rawPeer, ob *server.Observation) {
			d.send(d.request(codes.DELETE, "rd/"+ob.RegistrationID, nil))
			if m := d.mustRecv("De-register response"); m.Code != codes.Deleted {
				t.Fatalf("de-register: %v", m)
			}
			d.register("raw")
		},
	} {
		t.Run(name, func(t *testing.T) {
			overUDPAndDTLS(t, 30*time.Second, func(t *testing.T, h *harness, d *rawPeer) {
				ob, tok := d.observe(h, "/3/0/0", 1)
				d.notify(tok, 2, largeBody("A"), false)
				if _, _, _, ok := d.blockRequest(time.Second); !ok {
					t.Fatal("no Block2 request")
				}
				end(t, h, d, ob)
				done := h.readAsync("raw")
				req, ok := d.recv(time.Second) // a retransmission comes after 2 s
				if !ok || req.Options.HasOption(message.Block2) {
					t.Fatalf("got %v (%v), want the Read request", req, ok)
				}
				d.send(message.Message{Type: message.Acknowledgement, Code: codes.Content, MessageID: req.MessageID, Token: req.Token, Payload: []byte("x")})
				if err := <-done; err != nil {
					t.Error(err)
				}
				if m, ok := d.recv(4 * time.Second); ok {
					t.Errorf("got %v after the observation ended", m)
				}
				h.wantDelivered(ob)
			})
		})
	}
}

// An unprotected notification for an OSCORE observation is dropped, also when
// it is larger than one block: its token travels in the clear.
func TestLargeNotificationCannotBypassOSCORE(t *testing.T) {
	h := newHarness(t)
	o := h.b.EnableOSCORE()
	cp := clientParams("c1")
	_ = o.Put("urn:dev:o", cp.Reverse())
	c := h.oscoreDevice(testclient.Config{Endpoint: "urn:dev:o"}, cp)
	r, err := c.Register(h.ctx)
	oscoreCode(t, r, err, "2.01", true)
	ob, _, err := h.srv.Observe(h.ctx, "urn:dev:o", p("/3/0/0"), server.ObserveOptions{})
	if err != nil || ob == nil {
		t.Fatalf("observe: %v", err)
	}
	req, _ := c.LastRequest()
	forged := largeBody("X")
	attacker := h.rawPeer(t, "attacker", false)
	attacker.notify(req.Token, 100, forged, false)
	if n := attacker.serve(forged, false); n != 0 {
		t.Errorf("%d blocks requested from the attacker", n)
	}
	h.wantDelivered(ob)
}

// Blocks with another ETag belong to another representation (RFC 7959 §2.4).
func TestLargeNotificationETagChange(t *testing.T) {
	overUDPAndDTLS(t, 5*time.Second, func(t *testing.T, h *harness, d *rawPeer) {
		ob, tok := d.observe(h, "/3/0/0", 1)
		d.notify(tok, 2, largeBody("A"), true)
		if n := d.serve(largeBody("B"), true); n != 1 {
			t.Errorf("%d blocks requested, want 1", n)
		}
		h.wantDelivered(ob)
	})
}

// The device may answer with smaller blocks than requested; the next requests
// use that size (RFC 7959 §2.4). A block at another offset, or larger than
// requested, ends the transfer.
func TestLargeNotificationSmallerBlocks(t *testing.T) {
	overUDPAndDTLS(t, 5*time.Second, func(t *testing.T, h *harness, d *rawPeer) {
		ob, tok := d.observe(h, "/3/0/0", 1)
		body := largeBody("A")[:512] + largeBody("B")[:256] + largeBody("C")[:256] + largeBody("D")[:200]
		d.notify(tok, 2, body, false)
		for num := int64(2); num < 5; num++ {
			req, szx, got, ok := d.blockRequest(time.Second)
			wantSZX, wantNum := blockwise.SZX256, num
			if num == 2 {
				wantSZX, wantNum = blockwise.SZX512, 1
			}
			if !ok || szx != wantSZX || got != wantNum {
				t.Fatalf("got a request for block %d of %d bytes (%v), want block %d of %d", got, szx.Size(), ok, wantNum, wantSZX.Size())
			}
			d.answer(req, body, false, blockwise.SZX256, num)
		}
		d.serve(body, false)
		h.wantDelivered(ob, body)

		for i, bad := range []struct {
			good int // blocks answered as requested before
			szx  blockwise.SZX
			num  int64
		}{{0, blockwise.SZX256, 1}, {0, blockwise.SZX512, 2}, {1, blockwise.SZX1024, 1}} {
			d.notify(tok, uint32(3+i), body, false)
			for range bad.good {
				req, szx, num, _ := d.blockRequest(time.Second)
				d.answer(req, body, false, szx, num)
			}
			req, _, _, ok := d.blockRequest(time.Second)
			if !ok {
				t.Fatal("no Block2 request")
			}
			d.answer(req, body, false, bad.szx, bad.num)
			if n := d.serve(body, false); n != 0 {
				t.Errorf("transfer goes on after block %d of %d bytes", bad.num, bad.szx.Size())
			}
			h.wantDelivered(ob, body)
		}
	})
}

// The transfers of one device's observations run one after the other, on one
// goroutine, and none is lost.
func TestLargeNotificationsOfManyObservations(t *testing.T) {
	h := newHarness(t)
	d := h.rawPeer(t, "raw", false)
	d.register("raw")
	const n = 20
	obs, toks := make([]*server.Observation, n), make([]message.Token, n)
	for i := range obs {
		obs[i], toks[i] = d.observe(h, "/3/0/0", 1)
	}
	body := largeBody("A")
	before := runtime.NumGoroutine()
	for i, tok := range toks {
		d.notify(tok, 2, body, false)
		if i == 0 {
			d.acked()
			continue
		}
		time.Sleep(5 * time.Millisecond)
	}
	if got := runtime.NumGoroutine() - before; got > maxTransferGoroutines {
		t.Errorf("%d goroutines for %d transfers, want at most %d", got, n, maxTransferGoroutines)
	}
	d.serve(body, false)
	for _, ob := range obs {
		h.wantDelivered(ob, body)
	}
}

// maxTransferGoroutines is what a device's transfers may add: the one that
// fetches, its request's timer, and go-coap's replacement reader.
const maxTransferGoroutines = 4
