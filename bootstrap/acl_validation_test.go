package bootstrap

import (
	"errors"
	"strings"
	"testing"
)

// Proves: BS-25
func TestCreateACLRequiresCreateBit(t *testing.T) {
	for _, tc := range []struct {
		name string
		rights uint16
		invalid bool
	}{
		{"missing create", 15, true},
		{"create only", 16, false},
		{"create and other rights", 31, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &BootstrapConfig{ACLs: map[uint16]ACLConfig{2: {ObjectInstanceID: 65535, Owner: 65535, ACLs: map[uint16]uint16{0: tc.rights}}}}
			err := c.Validate()
			if tc.invalid && (!errors.Is(err, ErrInvalidConfig) || !strings.Contains(err.Error(), "BS-25")) {
				t.Fatalf("got %v, want BS-25 invalid config", err)
			}
			if !tc.invalid && err != nil { t.Fatal(err) }
		})
	}
}
