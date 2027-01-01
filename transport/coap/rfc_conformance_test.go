package coap

import (
	"bytes"
	"context"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/testclient"
	piondtls "github.com/pion/dtls/v4"
	"github.com/plgd-dev/go-coap/v3/message"
	"github.com/plgd-dev/go-coap/v3/message/codes"
	"github.com/plgd-dev/go-coap/v3/net/blockwise"
	"github.com/plgd-dev/go-coap/v3/udp/coder"
)

// These tests check the CoAP message layer under the LwM2M core against
// RFC 7252 and RFC 7959 (#982). The device is a plain socket, so nothing on
// its side retransmits, acknowledges or reassembles by itself.

// rawPeer is a device that sends and receives single CoAP datagrams.
type rawPeer struct {
	t    *testing.T
	ep   string
	conn net.Conn
	mid  int32
}

// overUDPAndDTLS runs f with a registered raw peer "raw" on each transport.
func overUDPAndDTLS(t *testing.T, timeout time.Duration, f func(*testing.T, *harness, *rawPeer)) {
	for _, secure := range []bool{false, true} {
		name := "udp"
		if secure {
			name = "dtls"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, func(c *server.Config) { c.RequestTimeout = timeout })
			p := h.rawPeer(t, "raw", secure)
			p.register("raw")
			f(t, h, p)
		})
	}
}

// rawPeer connects a device; more are DTLS options.
func (h *harness) rawPeer(t *testing.T, ep string, secure bool, more ...piondtls.ClientOption) *rawPeer {
	t.Helper()
	if secure {
		key := []byte("0123456789abcdef")
		if err := h.srv.Security().Put(server.SecurityInfo{Endpoint: ep, PSKIdentity: ep, PSKKey: key}); err != nil {
			t.Fatal(err)
		}
		return rawDTLSPeer(t, ep, h.dtls, with(testclient.PSKConfig(ep, key), more...))
	}
	conn, err := net.Dial("udp", h.addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return &rawPeer{t: t, ep: ep, conn: conn, mid: 1000}
}

// rawDTLSPeer connects a device to a DTLS listener.
func rawDTLSPeer(t *testing.T, ep, listener string, opts []piondtls.ClientOption) *rawPeer {
	t.Helper()
	addr, err := net.ResolveUDPAddr("udp", listener)
	if err != nil {
		t.Fatal(err)
	}
	// About 1 in 1000 handshakes stalls, on main too: try again.
	for range 3 {
		var conn *piondtls.Conn
		if conn, err = piondtls.Dial("udp", addr, opts...); err != nil {
			break
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		err = conn.HandshakeContext(ctx)
		cancel()
		if err == nil {
			t.Cleanup(func() { _ = conn.Close() })
			return &rawPeer{t: t, ep: ep, conn: conn, mid: 1000}
		}
		_ = conn.Close()
	}
	t.Fatal(err)
	return nil
}

func (p *rawPeer) send(m message.Message) {
	p.t.Helper()
	if err := p.write(m); err != nil {
		p.t.Fatal(err)
	}
}

func (p *rawPeer) write(m message.Message) error {
	size, err := coder.DefaultCoder.Size(m)
	if err != nil {
		return err
	}
	buf := make([]byte, size)
	if _, err := coder.DefaultCoder.Encode(m, buf); err != nil {
		return err
	}
	_, err = p.conn.Write(buf)
	return err
}

// recv returns the next datagram, or false after d.
func (p *rawPeer) recv(d time.Duration) (message.Message, bool) {
	p.t.Helper()
	buf := make([]byte, 2048)
	_ = p.conn.SetReadDeadline(time.Now().Add(d))
	n, err := p.conn.Read(buf)
	if err != nil {
		return message.Message{}, false
	}
	m := message.Message{Options: make(message.Options, 0, 32)}
	if _, err := coder.DefaultCoder.Decode(buf[:n], &m); err != nil {
		p.t.Fatal(err)
	}
	return m, true
}

func (p *rawPeer) mustRecv(what string) message.Message {
	p.t.Helper()
	m, ok := p.recv(3 * time.Second)
	if !ok {
		p.t.Fatalf("no %s", what)
	}
	return m
}

// request is a new CON request with its own message ID.
func (p *rawPeer) request(code codes.Code, path string, payload []byte, opts ...message.Option) message.Message {
	p.mid++
	m := message.Message{Type: message.Confirmable, Code: code, MessageID: p.mid, Token: message.Token{byte(p.mid >> 8), byte(p.mid)}, Payload: payload}
	for _, s := range strings.Split(path, "/") {
		m.Options = m.Options.Add(message.Option{ID: message.URIPath, Value: []byte(s)})
	}
	for _, o := range opts {
		m.Options = m.Options.Add(o)
	}
	return m
}

func registerQuery(ep string) []message.Option {
	var opts []message.Option
	for _, q := range []string{"ep=" + ep, "lt=300", "lwm2m=1.1"} {
		opts = append(opts, message.Option{ID: message.URIQuery, Value: []byte(q)})
	}
	return opts
}

func (p *rawPeer) register(ep string) {
	p.t.Helper()
	p.send(p.request(codes.POST, "rd", []byte("</3/0>"), registerQuery(ep)...))
	if r := p.mustRecv("Register response"); r.Code != codes.Created {
		p.t.Fatalf("register: %v", r)
	}
}

func uintOption(id message.OptionID, v uint32) message.Option {
	return message.Option{ID: id, Value: uintValue(v)}
}

func blockOption(id message.OptionID, szx blockwise.SZX, num int64, more bool) message.Option {
	v, _ := blockwise.EncodeBlockOption(szx, num, more)
	return uintOption(id, v)
}

// readAsync starts a Read of /3/0/0 and returns its result.
func (h *harness) readAsync(ep string) <-chan error {
	done := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		_, err := h.srv.Read(ctx, ep, p("/3/0/0"), server.ReadOptions{})
		done <- err
	}()
	return done
}

// mustAnswer reads a resource of d, which answers on the connection it has.
func (h *harness) mustAnswer(t *testing.T, d *rawPeer) {
	t.Helper()
	done := h.readAsync(d.ep)
	d.send(ack(d.mustRecv("Read request"), "x"))
	if err := <-done; err != nil {
		t.Errorf("Read of %s: %v", d.ep, err)
	}
}

// An unanswered request is sent again after 2-3 s, and then after twice the
// previous interval, with the same message ID (RFC 7252 §4.2).
//
// Proves: COAP-01
func TestRequestRetransmissionBacksOff(t *testing.T) {
	overUDPAndDTLS(t, 30*time.Second, func(t *testing.T, h *harness, d *rawPeer) {
		done := h.readAsync("raw")
		first := d.mustRecv("Read request")
		var gaps [2]time.Duration
		last := time.Now()
		for i := range gaps {
			m, ok := d.recv(8 * time.Second)
			if !ok {
				t.Fatalf("retransmission %d missing", i+1)
			}
			if m.MessageID != first.MessageID || !bytes.Equal(m.Token, first.Token) {
				t.Fatalf("retransmission %d is another message: %v, want %v", i+1, m, first)
			}
			now := time.Now()
			gaps[i], last = now.Sub(last), now
		}
		const slack = 500 * time.Millisecond // timer resolution and a loaded machine
		if gaps[0] < 1900*time.Millisecond || gaps[0] > 3*time.Second+slack {
			t.Errorf("first retransmission after %v, want 2-3 s", gaps[0])
		}
		if diff := gaps[1] - 2*gaps[0]; diff < -slack || diff > slack {
			t.Errorf("second retransmission after %v, want twice %v", gaps[1], gaps[0])
		}
		d.send(message.Message{Type: message.Acknowledgement, Code: codes.Content, MessageID: first.MessageID, Token: first.Token, Payload: []byte("x")})
		if err := <-done; err != nil {
			t.Errorf("Read answered after two retransmissions: %v", err)
		}
	})
}

// A Reset in reply to a request ends the exchange at once (RFC 7252 §4.2).
//
// Proves: COAP-02
func TestResetFailsRequest(t *testing.T) {
	overUDPAndDTLS(t, 5*time.Second, func(t *testing.T, h *harness, d *rawPeer) {
		done := h.readAsync("raw")
		req := d.mustRecv("Read request")
		d.send(message.Message{Type: message.Reset, Code: codes.Empty, MessageID: req.MessageID})
		select {
		case err := <-done:
			if err == nil {
				t.Fatal("Read succeeded after a Reset")
			}
		case <-time.After(time.Second):
			t.Fatal("Read still waiting 1 s after the Reset")
		}
	})
}

// A CoAP ping (an Empty CON) is answered with a Reset (RFC 7252 §4.3).
//
// Proves: COAP-03
func TestPingGetsReset(t *testing.T) {
	overUDPAndDTLS(t, 5*time.Second, func(t *testing.T, h *harness, d *rawPeer) {
		d.send(message.Message{Type: message.Confirmable, Code: codes.Empty, MessageID: 4242})
		if m := d.mustRecv("ping reply"); m.Type != message.Reset || m.Code != codes.Empty || m.MessageID != 4242 {
			t.Fatalf("ping reply %v, want an Empty RST with message ID 4242", m)
		}
	})
}

// A retransmitted Block1 block gets the original response, also when it is
// the last one, and the request takes effect once (RFC 7252 §4.5).
//
// Proves: COAP-04
func TestRetransmittedFinalBlock1(t *testing.T) {
	overUDPAndDTLS(t, 5*time.Second, func(t *testing.T, h *harness, d *rawPeer) {
		body := []byte("</3/0>,</4/0>,</5/0>")
		for num := int64(0); num < 2; num++ {
			more := num == 0
			end := min((num+1)*16, int64(len(body)))
			req := d.request(codes.POST, "rd", body[num*16:end], append(registerQuery("raw"), blockOption(message.Block1, blockwise.SZX16, num, more))...)
			want := codes.Created
			if more {
				want = codes.Continue
			}
			d.send(req)
			orig := d.mustRecv("block response")
			d.send(req)
			dup := d.mustRecv("response to the repeated block")
			if orig.Code != want || dup.Code != want || dup.MessageID != orig.MessageID {
				t.Fatalf("block %d: %v, repeated %v; want %v twice", num, orig, dup, want)
			}
			a, _ := orig.Options.LocationPath()
			if b, _ := dup.Options.LocationPath(); a != b {
				t.Fatalf("repeated block registered again: %s, then %s", a, b)
			}
		}
	})
}

// A notification larger than one block is completed with Block2 requests that
// carry a new token and no Observe, and delivered whole (RFC 7959 §2.6).
//
// Proves: COAP-05
func TestLargeNotificationFetchesRest(t *testing.T) {
	overUDPAndDTLS(t, 5*time.Second, func(t *testing.T, h *harness, d *rawPeer) {
		for _, composite := range []bool{false, true} {
			obs := make(chan *server.Observation, 1)
			go func() {
				var ob *server.Observation
				var err error
				if composite {
					ob, _, err = h.srv.ObserveComposite(h.ctx, "raw", []lwm2m.Path{p("/3/0/0")}, server.CompositeOptions{})
				} else {
					ob, _, err = h.srv.Observe(h.ctx, "raw", p("/3/0/0"), server.ObserveOptions{})
				}
				if err != nil {
					t.Error(err)
				}
				obs <- ob
			}()
			req := d.mustRecv("Observe request")
			d.send(message.Message{Type: message.Acknowledgement, Code: codes.Content, MessageID: req.MessageID, Token: req.Token,
				Options: message.Options{uintOption(message.Observe, 1), uintOption(message.ContentFormat, 0)}, Payload: []byte("small")})
			ob := <-obs
			if ob == nil {
				t.FailNow()
			}

			body := []byte(strings.Repeat("0123456789", 150)) // three 512-byte blocks
			block := func(num int64) []byte { return body[num*512 : min((num+1)*512, int64(len(body)))] }
			d.mid++
			d.send(message.Message{Type: message.Confirmable, Code: codes.Content, MessageID: d.mid, Token: req.Token,
				Options: message.Options{uintOption(message.Observe, 2), uintOption(message.ContentFormat, 0), blockOption(message.Block2, blockwise.SZX512, 0, true)}, Payload: block(0)})
			acked := false
			for num := int64(1); num < 3; {
				m := d.mustRecv("Block2 request")
				if m.Type == message.Acknowledgement && m.Code == codes.Empty && m.MessageID == d.mid {
					acked = true
					continue
				}
				v, err := m.Options.GetUint32(message.Block2)
				if err != nil || m.Code != req.Code || !bytes.Equal(m.Payload, req.Payload) {
					t.Fatalf("got %v, want the request for block %d", m, num)
				}
				if _, got, _, _ := blockwise.DecodeBlockOption(v); got != num {
					t.Fatalf("block %d requested, want %d", got, num)
				}
				if m.Options.HasOption(message.Observe) || bytes.Equal(m.Token, req.Token) {
					t.Fatalf("Block2 request %v reuses the observation", m)
				}
				d.send(message.Message{Type: message.Acknowledgement, Code: codes.Content, MessageID: m.MessageID, Token: m.Token,
					Options: message.Options{uintOption(message.ContentFormat, 0), blockOption(message.Block2, blockwise.SZX512, num, num < 2)}, Payload: block(num)})
				num++
			}
			if !acked {
				t.Error("the notification was not acknowledged")
			}
			n := notification(t, h, ob)
			if n.Response.Code != codes.Content || !bytes.Equal(n.Response.Payload, body) {
				t.Fatalf("notification %v with %d bytes, want 2.05 with %d", n.Response.Code, len(n.Response.Payload), len(body))
			}
		}
	})
}

// A malformed datagram is dropped; the peer stays usable (RFC 7252 §4.2, §4.3).
//
// Proves: COAP-06
func TestMalformedDatagramKeepsPeer(t *testing.T) {
	overUDPAndDTLS(t, 5*time.Second, func(t *testing.T, h *harness, d *rawPeer) {
		before := mustReg(t, h, "raw").Peer()
		d.sendMalformed()
		if r := d.exchange(d.request(codes.POST, "rd/"+mustReg(t, h, "raw").ID, nil)); r.Code != codes.Changed {
			t.Errorf("Update after a malformed datagram: %v, want 2.04", r)
		}
		if mustReg(t, h, "raw").Peer() != before {
			t.Error("the device has another connection")
		}
	})
}

func TestReadAfterMalformedDatagram(t *testing.T) {
	overUDPAndDTLS(t, 5*time.Second, func(t *testing.T, h *harness, d *rawPeer) {
		d.sendMalformed()
		h.mustAnswer(t, d)
	})
}

// sendMalformed sends datagrams that get no answer: a NON with the reserved
// token length 15 and a truncated header.
func (p *rawPeer) sendMalformed() {
	p.t.Helper()
	for _, b := range [][]byte{{0x5f, 0x01, 0x00, 0x01}, {0x40}} {
		if _, err := p.conn.Write(b); err != nil {
			p.t.Fatal(err)
		}
	}
	time.Sleep(100 * time.Millisecond)
}

// A peer whose handler is stuck and whose queue is full does not stop the
// listener from serving other peers.
func TestFullPeerQueueDoesNotBlockOthers(t *testing.T) {
	t.Parallel()
	release, stuck := make(chan struct{}), make(chan struct{}, 1)
	h := newHarness(t, func(c *server.Config) {
		c.OnNotificationPersist = func(server.Notification) error {
			stuck <- struct{}{}
			<-release
			return nil
		}
	})
	defer close(release)
	d := h.rawPeer(t, "raw", false)
	d.register("raw")
	observed := make(chan error, 1)
	go func() {
		_, _, err := h.srv.Observe(h.ctx, "raw", p("/3/0/0"), server.ObserveOptions{})
		observed <- err
	}()
	req := d.mustRecv("Observe request")
	d.send(message.Message{Type: message.Acknowledgement, Code: codes.Content, MessageID: req.MessageID, Token: req.Token,
		Options: message.Options{uintOption(message.Observe, 1), uintOption(message.ContentFormat, 0)}, Payload: []byte("a")})
	// Wait: go-coap starts a second reader for a peer with a request in flight.
	if err := <-observed; err != nil {
		t.Fatal(err)
	}
	d.send(message.Message{Type: message.Confirmable, Code: codes.Content, MessageID: 9000, Token: req.Token,
		Options: message.Options{uintOption(message.Observe, 2), uintOption(message.ContentFormat, 0)}, Payload: []byte("b")})
	select {
	case <-stuck:
	case <-time.After(3 * time.Second):
		t.Fatal("notification not handled")
	}
	for range 40 {
		d.send(d.request(codes.GET, "nothing", nil))
	}
	time.Sleep(100 * time.Millisecond)
	h.rawPeer(t, "other", false).register("other")
}
