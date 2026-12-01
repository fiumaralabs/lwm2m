package security

import (
	"encoding/hex"
	"testing"
)

func TestWeakPSK(t *testing.T) {
	tests := []struct {
		name, key string
		weak      bool
	}{
		{"short", "a5e112b03c7789d42e50c981a693ff", true},
		{"identical", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", true},
		{"ascending", "000102030405060708090a0b0c0d0e0f", true},
		{"descending", "fffefdfcfbfaf9f8f7f6f5f4f3f2f1f0", true},
		{"step_two", "020406080a0c0e10121416181a1c1e20", true},
		{"period_two", "a1b2a1b2a1b2a1b2a1b2a1b2a1b2a1b2", true},
		{"period_three", "a1b2c3a1b2c3a1b2c3a1b2c3a1b2c3a1", true},
		{"period_four", "a1b2c3d4a1b2c3d4a1b2c3d4a1b2c3d4", true},
		{"five_distinct", "01020304050103020405020301040502", true},
		{"random", "a5e112b03c7789d42e50c981a693ff06", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			key, err := hex.DecodeString(tt.key)
			if err != nil {
				t.Fatal(err)
			}
			if got := WeakPSK(key); (got != nil) != tt.weak {
				t.Fatalf("WeakPSK() error = %v, want weak %v", got, tt.weak)
			}
		})
	}
}
