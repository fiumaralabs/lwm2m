package coap

import (
	"bytes"
	"context"
	"sync"
	"time"

	"github.com/plgd-dev/go-coap/v3/message"
	"github.com/plgd-dev/go-coap/v3/message/codes"
	"github.com/plgd-dev/go-coap/v3/message/pool"
	"github.com/plgd-dev/go-coap/v3/mux"
	"github.com/plgd-dev/go-coap/v3/net/blockwise"
)

// maxBlock1Body is the default maximum reassembled request size.
const maxBlock1Body = 1 << 20

// block1Lifetime is EXCHANGE_LIFETIME: an unfinished transfer older than
// that is dropped.
const block1Lifetime = 247 * time.Second

// block1Key identifies one Block1 transfer of a connection: method, Uri-Path
// and Request-Tag (RFC 7959 §2.3, RFC 9175 §3). The token is not
// part of it: every block is its own exchange and may carry a new token,
// which Zephyr does. go-coap reassembles by token, so it passed the last
// block of a 4 KiB Send on its own (Zephyr interop test_blockwise_4).
type block1Key struct {
	code codes.Code
	path string
	tag  string
}

type block1Transfer struct {
	body    []byte
	lastNum int64
	expires time.Time
}

type block1Assembler struct {
	mu      sync.Mutex
	m       map[mux.Conn]map[block1Key]*block1Transfer
	swept   time.Time
	maxBody uint64
}

// blockOptionKey is the context key of a block option taken off a message.
type blockOptionKey struct{}

// takeBlock1 moves the Block1 option of a request into the message's
// context. go-coap then passes the block through its duplicate detection
// (RFC 7252 §4.5) and on to our handler without reassembling it, and caches
// the response to every block, so a retransmitted block gets the original
// response and never reaches the assembler.
func takeBlock1(req *pool.Message) {
	switch req.Code() {
	case codes.POST, codes.PUT, codes.FETCH, codes.IPATCH:
	default:
		return
	}
	takeBlock(req, message.Block1)
}

func takeBlock(m *pool.Message, id message.OptionID) {
	if opt, err := m.GetOptionUint32(id); err == nil {
		m.Remove(id)
		m.SetContext(context.WithValue(m.Context(), blockOptionKey{}, opt))
	}
}

// takenBlock returns the block option taken off m.
func takenBlock(m *pool.Message) (uint32, bool) {
	opt, ok := m.Context().Value(blockOptionKey{}).(uint32)
	return opt, ok
}

func (a *block1Assembler) limit() uint64 {
	if a.maxBody == 0 {
		return maxBlock1Body
	}
	return a.maxBody
}

// handle reassembles Block1 requests. It answers a non-final block with
// 2.31 Continue, or a bad one with an error, and returns true. For the final
// block it puts the whole body into m and returns false, as it does for a
// message without Block1.
func (a *block1Assembler) handle(w mux.ResponseWriter, m *mux.Message) bool {
	opt, ok := takenBlock(m.Message)
	if !ok || isResponseCode(m.Code()) {
		return false
	}
	szx, num, more, err := blockwise.DecodeBlockOption(opt)
	if err != nil {
		return a.reply(w, codes.BadRequest)
	}
	path, _ := m.Path()
	tag, _ := m.GetOptionBytes(optRequestTag)
	cc, key := w.Conn(), block1Key{code: m.Code(), path: path, tag: string(tag)}
	payload, err := m.ReadBody()
	if err != nil {
		return a.reply(w, codes.BadRequest)
	}
	if num == 0 && !more && uint64(len(payload)) <= a.limit() {
		m.SetBody(bytes.NewReader(payload))
		return false
	}
	now := time.Now()

	a.mu.Lock()
	defer a.mu.Unlock()
	if a.m == nil {
		a.m = map[mux.Conn]map[block1Key]*block1Transfer{}
	}
	t := a.m[cc][key]
	if num == 0 {
		a.sweep(now)
		t = &block1Transfer{lastNum: -1}
		if a.m[cc] == nil {
			a.m[cc] = map[block1Key]*block1Transfer{}
		}
		a.m[cc][key] = t
	}
	switch {
	case t == nil:
		return a.reply(w, codes.RequestEntityIncomplete) // 4.08: no block 0 seen
	case num == t.lastNum && more: // the same block again in a new message
		return a.replyContinue(w, opt)
	case num*szx.Size() != int64(len(t.body)):
		a.remove(cc, key)
		return a.reply(w, codes.RequestEntityIncomplete)
	case uint64(len(t.body))+uint64(len(payload)) > a.limit():
		a.remove(cc, key)
		return a.reply(w, codes.RequestEntityTooLarge)
	}
	t.body = append(t.body, payload...)
	t.lastNum, t.expires = num, now.Add(block1Lifetime)
	if more {
		return a.replyContinue(w, opt)
	}
	a.remove(cc, key)
	m.SetBody(bytes.NewReader(t.body))
	m.Remove(message.Size1)
	return false
}

// remove forgets a transfer. The caller holds mu.
func (a *block1Assembler) remove(cc mux.Conn, key block1Key) {
	if delete(a.m[cc], key); len(a.m[cc]) == 0 {
		delete(a.m, cc)
	}
}

// forget drops the transfers of a closed connection.
func (a *block1Assembler) forget(cc mux.Conn) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.m, cc)
}

// sweep drops expired transfers, now and then, as it visits all of them. The
// caller holds mu.
func (a *block1Assembler) sweep(now time.Time) {
	if now.Sub(a.swept) < 10*time.Second {
		return
	}
	a.swept = now
	for cc, transfers := range a.m {
		for k, t := range transfers {
			if now.After(t.expires) {
				a.remove(cc, k)
			}
		}
	}
}

func (a *block1Assembler) replyContinue(w mux.ResponseWriter, block uint32) bool {
	if w.SetResponse(codes.Continue, message.TextPlain, nil) == nil {
		w.Message().SetOptionUint32(message.Block1, block)
	}
	return true
}

func (a *block1Assembler) reply(w mux.ResponseWriter, code codes.Code) bool {
	if w.SetResponse(code, message.TextPlain, nil) == nil && code == codes.RequestEntityTooLarge {
		w.Message().SetOptionUint32(message.Size1, uint32(a.limit()))
	}
	return true
}
