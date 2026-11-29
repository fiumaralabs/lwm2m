package bootstrap

import (
	"crypto/tls"
	"net"
	"strings"
	"testing"

	"github.com/fiumaralabs/lwm2m/transport/coap"
)

func TestBootstrapTCPAddress(t *testing.T) {
	for _, tc := range []struct {
		name, addr, want string
		cfg              *tls.Config
	}{
		{"plain", "localhost", "localhost:5683", nil},
		{"tls", "localhost", "localhost:5684", &tls.Config{}},
		{"explicit", "localhost:1234", "localhost:1234", &tls.Config{}},
		{"ephemeral", ":0", ":0", nil},
		{"ipv6", "::1", "[::1]:5684", &tls.Config{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := bootstrapTCPAddress(tc.addr, tc.cfg); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestSharedWithPort(t *testing.T) {
	for _, tc := range []struct{ addr, want string }{
		{"example.com", "example.com:5683"},
		{"example.com:1234", "example.com:1234"},
		{":0", ":0"},
		{"::1", "[::1]:5683"},
		{"[::1]:1234", "[::1]:1234"},
	} {
		t.Run(tc.addr, func(t *testing.T) {
			if got := coap.WithPort(tc.addr, "5683"); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestListenTLSEphemeralPort(t *testing.T) {
	for _, cfg := range []*tls.Config{nil, {}} {
		s := New(Config{})
		addr, err := s.ListenTLS("127.0.0.1:0", cfg)
		if err != nil {
			t.Fatal(err)
		}
		if addr.(*net.TCPAddr).Port == 0 {
			t.Fatalf("listener has no assigned port: %v", addr)
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

// Invalid hostnames fail before binding; the error must not be a missing port.
func TestListenTLSDefaultsPort(t *testing.T) {
	for _, tc := range []struct {
		name string
		cfg  *tls.Config
	}{
		{"TCP", nil},
		{"TLS", &tls.Config{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := New(Config{})
			defer s.Close()
			_, err := s.ListenTLS("invalid host", tc.cfg)
			if err == nil || strings.Contains(err.Error(), "missing port") {
				t.Fatalf("expected host resolution error with a default port, got %v", err)
			}
		})
	}
}
