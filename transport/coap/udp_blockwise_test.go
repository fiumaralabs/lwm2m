package coap

import (
	"bytes"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/codec"
	"github.com/fiumaralabs/lwm2m/codec/senml"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/plgd-dev/go-coap/v3/message"
	"github.com/plgd-dev/go-coap/v3/message/codes"
	"github.com/plgd-dev/go-coap/v3/net/blockwise"
	"github.com/plgd-dev/go-coap/v3/udp/coder"
)

// Block-wise requests to a device, and transfers over a network that loses
// blocks (RFC 7959).

// receive takes a Block1 request, asks for blocks of at most szx, and answers
// the last one with code and payload. It returns that block and the body.
func (p *rawPeer) receive(szx blockwise.SZX, code codes.Code, payload string, opts ...message.Option) (last message.Message, body []byte) {
	p.t.Helper()
	replies := map[int32]message.Message{}
	for {
		m, ok := p.recv(10 * time.Second) // a lost block is sent again after 2-3 s
		if !ok {
			p.t.Fatalf("no Block1 request after %d bytes", len(body))
		}
		if r, ok := replies[m.MessageID]; ok {
			p.send(r)
			continue
		}
		v, err := m.Options.GetUint32(message.Block1)
		if err != nil {
			p.t.Fatalf("got %v, want a Block1 request", m)
		}
		got, num, more, _ := blockwise.DecodeBlockOption(v)
		if num*got.Size() != int64(len(body)) || len(body) > 0 && got > szx {
			p.t.Fatalf("block %d of %d bytes after %d bytes, want blocks of at most %d", num, got.Size(), len(body), szx.Size())
		}
		// The first block counts in full, also when the device asks for
		// smaller ones from then on (RFC 7959 §3.2).
		got = min(got, szx)
		body = append(body, m.Payload...)
		r := message.Message{Type: message.Acknowledgement, Code: codes.Continue, MessageID: m.MessageID, Token: m.Token}
		if !more {
			r.Code, r.Payload = code, []byte(payload)
			for _, o := range opts {
				r.Options = r.Options.Add(o)
			}
		}
		r.Options = r.Options.Add(blockOption(message.Block1, got, num, more))
		replies[m.MessageID] = r
		p.send(r)
		if !more {
			return m, body
		}
	}
}

type result struct {
	r   *server.Response
	err error
}

func async(f func() (*server.Response, error)) <-chan result {
	done := make(chan result, 1)
	go func() { r, err := f(); done <- result{r, err} }()
	return done
}

// writeFirmware registers d with a firmware object and starts a Write of body
// to it.
func (h *harness) writeFirmware(d *rawPeer, body []byte) <-chan result {
	h.t.Helper()
	m := d.request(codes.POST, "rd", []byte("</3/0>,</5/0>"), registerQuery(d.ep)...)
	if r := d.exchange(m); r.Code != codes.Created {
		h.t.Fatalf("register: %v", r)
	}
	return h.write(body)
}

// write starts a Write of body to /5/0/0 of "raw".
func (h *harness) write(body []byte) <-chan result {
	return async(func() (*server.Response, error) {
		return h.srv.Write(h.ctx, "raw", p("/5/0/0"), []lwm2m.Node{lwm2m.ValueNode(p("/5/0/0"), lwm2m.Opaque(body))}, server.WriteOptions{})
	})
}

// numbered is a body of n bytes in which no two blocks are equal.
func numbered(n int) []byte {
	var b []byte
	for i := 0; len(b) < n; i++ {
		b = fmt.Appendf(b, "%07d ", i)
	}
	return b[:n]
}

// The path list of a composite read may be larger than one block.
func TestCompositeReadWithLongPathList(t *testing.T) {
	overUDPAndDTLS(t, 10*time.Second, func(t *testing.T, h *harness, d *rawPeer) {
		var paths []lwm2m.Path
		for i := range uint16(200) {
			paths = append(paths, lwm2m.NewPath(3303, i, 5700))
		}
		cf := lwm2m.FormatSenMLJSON
		done := async(func() (*server.Response, error) {
			return h.srv.ReadComposite(h.ctx, "raw", paths, server.CompositeOptions{Format: &cf})
		})
		last, body := d.receive(blockwise.SZX512, codes.Content, `[{"n":"/3303/0/5700","v":21}]`, uintOption(message.ContentFormat, uint32(cf)))
		if last.Code != codes.FETCH || len(body) < 3*512 {
			t.Errorf("%v with %d bytes, want a FETCH of several blocks", last.Code, len(body))
		}
		c, err := codec.For(cf)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := c.(senml.Codec).DecodePaths(body); err != nil || !slices.Equal(got, paths) {
			t.Errorf("the device got %d paths (%v), want %d", len(got), err, len(paths))
		}
		o := <-done
		r := mustResp(t, o.r, o.err, "2.05")
		if len(r.Nodes) != 1 || r.Nodes[0].Path != paths[0] {
			t.Errorf("response %+v", r)
		}
	})
}

// A device that asks for smaller blocks in its first 2.31 gets the rest in
// that size (RFC 7959 §2.3).
func TestBlock1SmallerBlocks(t *testing.T) {
	overUDPAndDTLS(t, 10*time.Second, func(t *testing.T, h *harness, d *rawPeer) {
		want := numbered(1500)
		done := h.writeFirmware(d, want)
		if _, body := d.receive(blockwise.SZX128, codes.Changed, ""); !bytes.Equal(body, want) {
			t.Errorf("the device got %d bytes, want %d", len(body), len(want))
		}
		o := <-done
		mustResp(t, o.r, o.err, "2.04")
	})
}

// As above, with a 4.13 for the first block: a hint to try the smaller size in
// its Block1 option (RFC 7959 §2.9.3).
func TestBlock1SmallerBlocksAfter413(t *testing.T) {
	t.Skip("https://github.com/fiumaralabs/lwm2m/issues/1011: a 4.13 ends the transfer")
	overUDPAndDTLS(t, 10*time.Second, func(t *testing.T, h *harness, d *rawPeer) {
		want := numbered(1500)
		done := h.writeFirmware(d, want)
		m := d.mustRecv("first block")
		d.send(message.Message{Type: message.Acknowledgement, Code: codes.RequestEntityTooLarge, MessageID: m.MessageID, Token: m.Token,
			Options: message.Options{blockOption(message.Block1, blockwise.SZX128, 0, true)}})
		if _, body := d.receive(blockwise.SZX128, codes.Changed, ""); !bytes.Equal(body, want) {
			t.Errorf("the device got %d bytes, want %d", len(body), len(want))
		}
		o := <-done
		mustResp(t, o.r, o.err, "2.04")
	})
}

// A Read whose representation changes during the transfer (another ETag)
// fails or starts again; it never returns a mix (RFC 7959 §2.4).
func TestReadETagChange(t *testing.T) {
	overUDPAndDTLS(t, 3*time.Second, func(t *testing.T, h *harness, d *rawPeer) {
		done := async(func() (*server.Response, error) {
			return h.srv.Read(h.ctx, "raw", p("/3/0/0"), server.ReadOptions{})
		})
		a, b := largeBody("A"), largeBody("B")
		d.answer(d.mustRecv("Read request"), a, true, blockwise.SZX512, 0)
		for changed := false; ; {
			select {
			case o := <-done:
				if !changed {
					t.Fatal("no block of the new value was requested")
				}
				if o.err == nil && string(o.r.Payload) != b {
					t.Errorf("Read returned %d bytes, %d of the old value", len(o.r.Payload), strings.Count(string(o.r.Payload), "A"))
				}
				return
			default:
			}
			if req, szx, num, ok := d.blockRequest(100 * time.Millisecond); ok {
				d.answer(req, b, true, szx, num)
				changed = true
			}
		}
	})
}

// loseOnce drops the first copy of the datagrams that carry CoAP messages
// chosen by lose, and returns how many it dropped.
func (p *udpProxy) loseOnce(lose func(up bool, m message.Message) bool) *atomic.Int32 {
	var n atomic.Int32
	seen := map[string]bool{} // pass holds p.mu
	p.mu.Lock()
	defer p.mu.Unlock()
	p.tamper = func(d datagram) []byte {
		m := message.Message{Options: make(message.Options, 0, 32)}
		if _, err := coder.DefaultCoder.Decode(d.data, &m); err != nil {
			return d.data // not on the test's goroutine, so no Fatal
		}
		k := fmt.Sprint(d.up, m.Type, m.MessageID)
		if !seen[k] && lose(d.up, m) {
			seen[k] = true
			n.Add(1)
			return nil
		}
		return d.data
	}
	return &n
}

// alternate chooses by turns a request and a response of a transfer, so that
// each block is lost once in one direction.
func alternate(block message.OptionID, requestsUp bool) func(bool, message.Message) bool {
	return func(up bool, m message.Message) bool {
		v, err := m.Options.GetUint32(block)
		if err != nil {
			return false
		}
		_, num, _, _ := blockwise.DecodeBlockOption(v)
		return (up == requestsUp) == (num%2 == 0)
	}
}

// lossyPeer is a registered device behind a proxy.
func (h *harness) lossyPeer(t *testing.T) (*udpProxy, *rawPeer) {
	px, d := h.through(t, "raw")
	d.register("raw")
	return px, d
}

// Four blocks, so that the reply to the last one is lost: its repeat must not
// take effect again.
//
// Proves: COAP-04
func TestBlock1FromDeviceLosesEachBlock(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	px, d := h.lossyPeer(t)
	lost := px.loseOnce(alternate(message.Block1, true))
	text := string(numbered(1900))
	body := fmt.Appendf(nil, `[{"n":"/3/0/0","vs":%q}]`, text)
	for num := int64(0); num*512 < int64(len(body)); num++ {
		end := min((num+1)*512, int64(len(body)))
		more := end < int64(len(body))
		want := codes.Continue
		if !more {
			want = codes.Changed
		}
		m := d.request(codes.POST, "dp", body[num*512:end], uintOption(message.ContentFormat, uint32(lwm2m.FormatSenMLJSON)),
			blockOption(message.Block1, blockwise.SZX512, num, more))
		if r := d.exchange(m); r.Code != want {
			t.Fatalf("block %d: %v, want %v", num, r, want)
		}
	}
	d.settle()
	if lost.Load() != 4 {
		t.Errorf("%d datagrams lost, want one for each block", lost.Load())
	}
	h.ev.mu.Lock()
	defer h.ev.mu.Unlock()
	var got []string
	for _, e := range h.ev.l {
		if e, ok := e.(server.SendReceived); ok {
			got = append(got, e.Nodes[0].Value.Str)
		}
	}
	if len(got) != 1 || got[0] != text {
		t.Errorf("%d Sends received, want one with the body sent", len(got))
	}
}

func TestBlock1ToDeviceLosesEachBlock(t *testing.T) {
	t.Parallel()
	h := newHarness(t, func(c *server.Config) { c.RequestTimeout = 15 * time.Second })
	px, d := h.lossyPeer(t)
	lost := px.loseOnce(alternate(message.Block1, false))
	want := numbered(1500)
	done := h.writeFirmware(d, want)
	_, body := d.receive(blockwise.SZX512, codes.Changed, "")
	if !bytes.Equal(body, want) {
		t.Errorf("the device got %d bytes, want %d", len(body), len(want))
	}
	o := <-done
	mustResp(t, o.r, o.err, "2.04")
	if lost.Load() != 3 {
		t.Errorf("%d datagrams lost, want one for each block", lost.Load())
	}
}

func TestBlock2FromDeviceLosesEachBlock(t *testing.T) {
	t.Parallel()
	h := newHarness(t, func(c *server.Config) { c.RequestTimeout = 15 * time.Second })
	px, d := h.lossyPeer(t)
	lost := px.loseOnce(alternate(message.Block2, false))
	want := string(numbered(1500))
	done := async(func() (*server.Response, error) {
		return h.srv.Read(h.ctx, "raw", p("/3/0/0"), server.ReadOptions{})
	})
	for {
		select {
		case o := <-done:
			if r := mustResp(t, o.r, o.err, "2.05"); string(r.Payload) != want {
				t.Errorf("Read returned %d bytes, want %d", len(r.Payload), len(want))
			}
			// The request for block 0 has no Block2, so its response is not lost.
			if lost.Load() != 2 {
				t.Errorf("%d datagrams lost, want 2", lost.Load())
			}
			return
		default:
		}
		req, ok := d.recv(100 * time.Millisecond)
		if !ok {
			continue
		}
		num := int64(0)
		if v, err := req.Options.GetUint32(message.Block2); err == nil {
			_, num, _, _ = blockwise.DecodeBlockOption(v)
		}
		d.answer(req, want, false, blockwise.SZX512, num)
	}
}
