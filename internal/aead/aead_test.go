package aead

import "testing"

func TestAlgorithms(t *testing.T) {
	// RFC 8152 sections 10.1 and 10.2. Sizes are in bytes.
	tests := []struct {
		id, key, nonce, tag int
	}{
		{1, 16, 12, 16}, {2, 24, 12, 16}, {3, 32, 12, 16},
		{10, 16, 13, 8}, {11, 32, 13, 8}, {12, 16, 7, 8}, {13, 32, 7, 8},
		{30, 16, 13, 16}, {31, 32, 13, 16}, {32, 16, 7, 16}, {33, 32, 7, 16},
	}
	for _, tt := range tests {
		info, ok := Lookup(int64(tt.id))
		if !ok || info.Key != tt.key || info.Nonce != tt.nonce || info.Tag != tt.tag {
			t.Errorf("algorithm %d: got %+v, %v; want key=%d nonce=%d tag=%d", tt.id, info, ok, tt.key, tt.nonce, tt.tag)
			continue
		}
		cipher, err := New(tt.id, make([]byte, tt.key))
		if err != nil {
			t.Errorf("algorithm %d: %v", tt.id, err)
		} else if cipher.NonceSize() != tt.nonce || cipher.Overhead() != tt.tag {
			t.Errorf("algorithm %d: cipher nonce=%d tag=%d", tt.id, cipher.NonceSize(), cipher.Overhead())
		}
	}
	if _, ok := Lookup(-1); ok {
		t.Error("unknown algorithm unexpectedly found")
	}
	if _, err := New(-1, nil); err == nil {
		t.Error("unknown algorithm unexpectedly constructed")
	}
}
