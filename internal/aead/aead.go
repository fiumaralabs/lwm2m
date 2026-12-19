// Package aead provides the shared COSE AEAD algorithm parameters.
package aead

import (
	"crypto/aes"
	"crypto/cipher"
	"fmt"

	"github.com/pion/dtls/v4/pkg/crypto/ccm"
)

type Info struct{ Key, Nonce, Tag int }

// Algorithms maps COSE algorithm identifiers to byte lengths.
var Algorithms = map[int]Info{
	1: {16, 12, 16}, 2: {24, 12, 16}, 3: {32, 12, 16},
	10: {16, 13, 8}, 11: {32, 13, 8}, 12: {16, 7, 8}, 13: {32, 7, 8},
	30: {16, 13, 16}, 31: {32, 13, 16}, 32: {16, 7, 16}, 33: {32, 7, 16},
}

func Lookup(id int64) (Info, bool) {
	if int64(int(id)) != id {
		return Info{}, false
	}
	info, ok := Algorithms[int(id)]
	return info, ok
}

func New(id int, key []byte) (cipher.AEAD, error) {
	info, ok := Algorithms[id]
	if !ok {
		return nil, fmt.Errorf("unsupported AEAD algorithm %d", id)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	if id >= 1 && id <= 3 {
		return cipher.NewGCM(block)
	}
	return ccm.NewCCM(block, info.Tag, info.Nonce)
}
