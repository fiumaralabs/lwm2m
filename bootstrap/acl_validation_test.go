package bootstrap

import (
	"errors"
	"strings"
	"testing"
)

// Proves: BS-26
func TestACLServerReferences(t *testing.T) {
	security := func(id uint16, bs bool) SecurityConfig {
		return SecurityConfig{URI: "coap://server", SecurityMode: ModeNoSec, ServerID: &id, BootstrapServer: bs}
	}
	for _, tc := range []struct {
		name     string
		servers  map[uint16]ServerConfig
		security map[uint16]SecurityConfig
		owner    uint16
		ssid     uint16
		invalid  bool
	}{
		{"partial config", nil, nil, 7, 8, false},
		{"bootstrap only is partial", nil, map[uint16]SecurityConfig{0: security(9, true)}, 7, 8, false},
		{"server account", map[uint16]ServerConfig{0: {ShortID: 1}}, nil, 1, 1, false},
		{"default rights", map[uint16]ServerConfig{0: {ShortID: 1}}, nil, 1, 0, false},
		{"bootstrap owner", map[uint16]ServerConfig{0: {ShortID: 1}}, nil, 65535, 1, false},
		{"security account", nil, map[uint16]SecurityConfig{0: security(2, false)}, 2, 2, false},
		{"union of accounts", map[uint16]ServerConfig{0: {ShortID: 1}}, map[uint16]SecurityConfig{0: security(2, false)}, 1, 2, false},
		{"unknown owner", map[uint16]ServerConfig{0: {ShortID: 1}}, nil, 2, 1, true},
		{"unknown ACL server", nil, map[uint16]SecurityConfig{0: security(2, false)}, 2, 3, true},
		{"bootstrap server is not account", map[uint16]ServerConfig{0: {ShortID: 1}}, map[uint16]SecurityConfig{0: security(2, true)}, 1, 2, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &BootstrapConfig{Servers: tc.servers, Security: tc.security, ACLs: map[uint16]ACLConfig{4: {Owner: tc.owner, ACLs: map[uint16]uint16{tc.ssid: 1}}}}
			err := c.Validate()
			if tc.invalid && (!errors.Is(err, ErrInvalidConfig) || !strings.Contains(err.Error(), "BS-26")) {
				t.Fatalf("got %v, want BS-26 invalid config", err)
			}
			if !tc.invalid && err != nil {
				t.Fatal(err)
			}
		})
	}
}

// Proves: BS-25
func TestCreateACLRequiresCreateBit(t *testing.T) {
	for _, tc := range []struct {
		name    string
		rights  uint16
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
			if !tc.invalid && err != nil {
				t.Fatal(err)
			}
		})
	}
}
