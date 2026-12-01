package mqtt

import (
	"bytes"
	"container/list"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"log"
	"sync"
	"unicode/utf8"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/security/cose"
	"github.com/fxamacker/cbor/v2"
)

// COSEKey is the keying material of one /23 LwM2M COSE instance (Core
// E.10). When the client's /0 instance for this Server links it
// (/0/x/27), every message on the endpoint's topic is a COSE_Encrypt0
// (T §8.8) under this one symmetric key, in both directions.
type COSEKey struct {
	KID string // res 0; sent as the kid header, checked when a peer sends one
	Alg int64  // res 1, RFC 8152 Tbl 9/10 (e.g. cose.AESCCM16_64_128)
	// Key is res 2. E.10 types it String, so the key octets are the
	// string's UTF-8 octets and must be valid UTF-8.
	// ponytail: no encoding (hex, base64) is defined for /23/x/2; raw octets until OMA says otherwise.
	Key []byte
}

// Validate checks the algorithm, the key length and the String typing.
func (k COSEKey) Validate() error {
	if _, err := cose.AEAD(k.Alg, k.Key); err != nil {
		return err
	}
	if !utf8.Valid(k.Key) || !utf8.ValidString(k.KID) {
		return errors.New("mqtt: /23 KID and Key are String resources and must be UTF-8 (Core E.10)")
	}
	return nil
}

// Nodes returns the /23 instance at inst for a Bootstrap-Write.
func (k COSEKey) Nodes(inst uint16) ([]lwm2m.Node, error) {
	if err := k.Validate(); err != nil {
		return nil, err
	}
	p := lwm2m.NewPath(23, inst)
	return []lwm2m.Node{
		lwm2m.ValueNode(p.Append(0), lwm2m.String(k.KID)),
		lwm2m.ValueNode(p.Append(1), lwm2m.Integer(k.Alg)),
		lwm2m.ValueNode(p.Append(2), lwm2m.String(string(k.Key))),
	}, nil
}

// outer is the Outer_Wrapper of T §8.6.
type outer struct {
	Wrapper cbor.RawMessage `cbor:"1,keyasint"`
	Inner   cbor.RawMessage `cbor:"2,keyasint"`
}

// seal protects m as Outer_Wrapper{1: bstr .cbor [COSE_Encrypt0], 2: {}}.
// The plaintext is the whole LwM2M message map. T §8.6 does not say what
// key 2 holds once the message is encrypted; repeating it in clear would
// defeat the confidentiality §8.6 asks for, so it is an empty map.
// The external AAD is empty: §8.6 defines none.
// Random IVs have no sequence number defined by T §8.
func seal(k *COSEKey, m *Message) ([]byte, error) {
	pt, err := Marshal(m)
	if err != nil {
		return nil, err
	}
	n, err := cose.NonceSize(k.Alg)
	if err != nil {
		return nil, err
	}
	iv := make([]byte, n)
	if _, err := rand.Read(iv); err != nil {
		return nil, err
	}
	c0, err := cose.Seal(k.Alg, k.Key, []byte(k.KID), iv, pt, nil)
	if err != nil {
		return nil, err
	}
	arr, err := encMode.Marshal([]cbor.RawMessage{c0})
	if err != nil {
		return nil, err
	}
	w, _ := encMode.Marshal(arr) // bstr .cbor Msg_Wrapper
	return encMode.Marshal(outer{Wrapper: w, Inner: []byte{0xa0}})
}

var errUnprotected = errors.New("mqtt: message is not COSE-protected")

// unwrap decodes b. With k nil a COSE-protected message is refused;
// with k set an unprotected one is decoded but reported with
// errUnprotected so the caller can answer it (T §8.8: COSE is a MUST).
func unwrap(b []byte, k *COSEKey, accept ...func([]byte) error) (*Message, error) {
	var o outer
	if err := cbor.Unmarshal(b, &o); err == nil && len(o.Inner) > 0 && o.Inner[0]>>5 == 5 { // key 2 is a map
		if len(o.Wrapper) > 0 && o.Wrapper[0] != 0xf6 { // msg-wrapper is not nil
			if k == nil {
				return nil, errors.New("mqtt: COSE-protected message, no /23 key for this endpoint")
			}
			pt, iv, err := openWrapper(k, o.Wrapper)
			if err != nil {
				return nil, err
			}
			m, err := decode(pt)
			if err != nil {
				return nil, err
			}
			if len(accept) > 0 {
				if err := accept[0](iv); err != nil {
					return nil, err
				}
			}
			return m, nil
		}
		b = o.Inner
	}
	m, err := decode(b)
	if err == nil && k != nil {
		return m, errUnprotected
	}
	return m, err
}

// openWrapper decrypts the first COSE_Encrypt0 of a Msg_Wrapper that
// opens under k. COSE_Encrypt (with recipients) needs key distribution
// /23 cannot express, so it is not tried.
func openWrapper(k *COSEKey, w cbor.RawMessage) ([]byte, []byte, error) {
	var inner []byte
	if err := cbor.Unmarshal(w, &inner); err != nil {
		return nil, nil, fmt.Errorf("mqtt: msg-wrapper is not a bstr: %w", err)
	}
	var list []cbor.RawMessage
	if err := cbor.Unmarshal(inner, &list); err != nil {
		return nil, nil, fmt.Errorf("mqtt: msg-wrapper is not a COSE array: %w", err)
	}
	err := errors.New("mqtt: empty msg-wrapper")
	for _, c := range list {
		var pt, kid []byte
		if pt, kid, err = cose.Open(k.Alg, k.Key, c, nil); err != nil {
			continue
		}
		if kid != nil && string(kid) != k.KID {
			err = fmt.Errorf("mqtt: kid %q, want %q", kid, k.KID)
			continue
		}
		iv, e := coseIV(c)
		if e != nil {
			return nil, nil, e
		}
		return pt, iv, nil
	}
	return nil, nil, err
}

// coseIV reads the same protected or unprotected IV accepted by cose.Open.
func coseIV(msg []byte) ([]byte, error) {
	msg = bytes.TrimPrefix(msg, []byte{0xd0})
	var fields []cbor.RawMessage
	if err := cbor.Unmarshal(msg, &fields); err != nil || len(fields) != 3 {
		return nil, errors.New("mqtt: invalid COSE headers")
	}
	var protected []byte
	var p, u map[int64]cbor.RawMessage
	if err := cbor.Unmarshal(fields[0], &protected); err != nil {
		return nil, err
	}
	if len(protected) > 0 {
		if err := cbor.Unmarshal(protected, &p); err != nil {
			return nil, err
		}
	}
	if err := cbor.Unmarshal(fields[1], &u); err != nil {
		return nil, err
	}
	raw := p[cose.HdrIV]
	if raw == nil {
		raw = u[cose.HdrIV]
	}
	var iv []byte
	if err := cbor.Unmarshal(raw, &iv); err != nil {
		return nil, err
	}
	return iv, nil
}

var errReplay = errors.New("mqtt: repeated COSE IV")

type replayPeer struct {
	id   replayID
	ivs  map[string]struct{}
	ring []string
	next int
}
type replayID struct {
	endpoint string
	key      [32]byte
	alg      int64
	kid      string
}
type replayCache struct {
	mu     sync.Mutex
	peers  map[replayID]*list.Element
	lru    list.List
	logged sync.Once
}

// unwrapInbound records only authenticated, decoded messages. The mutex makes
// replay detection atomic across concurrent broker callbacks.
func (b *Binding) unwrapInbound(ep string, data []byte, k *COSEKey) (*Message, error) {
	size := 1024
	if b.cfg.COSEReplayWindow != nil {
		size = *b.cfg.COSEReplayWindow
	}
	if size <= 0 || k == nil {
		return unwrap(data, k)
	}
	if size > 4096 {
		size = 4096
	}
	id := replayID{endpoint: ep, key: sha256.Sum256(k.Key), alg: k.Alg, kid: k.KID}
	return unwrap(data, k, func(iv []byte) error {
		c := &b.replay
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.peers == nil {
			c.peers = make(map[replayID]*list.Element)
		}
		e := c.peers[id]
		if e == nil {
			if c.lru.Len() == 256 {
				oldest := c.lru.Back()
				delete(c.peers, oldest.Value.(*replayPeer).id)
				c.lru.Remove(oldest)
			}
			e = c.lru.PushFront(&replayPeer{id: id, ivs: make(map[string]struct{})})
			c.peers[id] = e
		} else {
			c.lru.MoveToFront(e)
		}
		p := e.Value.(*replayPeer)
		s := string(iv)
		if _, ok := p.ivs[s]; ok {
			c.logged.Do(func() { log.Print("mqtt: repeated COSE IV rejected (further replays suppressed)") })
			return errReplay
		}
		if len(p.ring) < size {
			p.ring = append(p.ring, s)
		} else {
			delete(p.ivs, p.ring[p.next])
			p.ring[p.next] = s
			p.next = (p.next + 1) % size
		}
		p.ivs[s] = struct{}{}
		return nil
	})
}
