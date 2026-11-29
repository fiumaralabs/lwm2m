package id

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"sync"
	"time"
)

var mu sync.Mutex
var last int64 = -1
var entropy [10]byte
var crockford = base32.NewEncoding("0123456789ABCDEFGHJKMNPQRSTVWXYZ").WithPadding(base32.NoPadding)

// Deterministic returns a ULID derived from the timestamp and seed.
func Deterministic(prefix string, t time.Time, seed []byte) string {
	sum := sha256.Sum256(seed)
	return encode(prefix, t.UnixMilli(), sum[:10])
}

// New returns a prefixed ULID, strictly increasing across calls regardless of clock rollback.
func New(prefix string) string {
	mu.Lock()
	defer mu.Unlock()
	if now := time.Now().UnixMilli(); now > last {
		rand.Read(entropy[:])
		last = now
	} else {
		for i := len(entropy) - 1; i >= 0; i-- {
			entropy[i]++
			if entropy[i] != 0 {
				break
			}
			if i == 0 {
				last++
			}
		}
	}
	return encode(prefix, last, entropy[:])
}

func encode(prefix string, timestamp int64, entropy []byte) string {
	var raw [17]byte
	for i := range 6 {
		raw[5-i] = byte(uint64(timestamp) >> (8 * i))
	}
	copy(raw[6:], entropy)
	for i := len(raw) - 1; i > 0; i-- {
		raw[i] = raw[i-1]<<6 | raw[i]>>2
	}
	raw[0] >>= 2
	return prefix + "_" + crockford.EncodeToString(raw[:])[:26]
}
