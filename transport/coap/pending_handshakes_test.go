package coap

import (
	"crypto/tls"
	"net"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/internal/conntest"
	piondtls "github.com/pion/dtls/v4"
)

func dtlsHandshakes(t *testing.T, limit, n int, wait time.Duration) int {
	b := New(newHarness(t).srv, WithMaxPendingHandshakes(limit))
	t.Cleanup(func() { _ = b.Close() })
	return conntest.DTLSHandshakes(t, n, wait, func(a string, opts ...piondtls.ServerOption) (net.Addr, error) {
		return b.ListenDTLS(a, DTLSConfig{Options: opts})
	})
}

func tlsHandshakes(t *testing.T, limit, n int, wait time.Duration) int {
	b := New(newHarness(t).srv, WithMaxPendingHandshakes(limit))
	t.Cleanup(func() { _ = b.Close() })
	return conntest.TLSHandshakes(t, n, wait, func(a string, cfg *tls.Config) (net.Addr, error) { return b.ListenTLS(a, cfg) })
}

func TestPendingHandshakeLimit(t *testing.T) {
	t.Run("dtls", func(t *testing.T) { conntest.PendingLimit(t, dtlsHandshakes) })
	t.Run("tls", func(t *testing.T) { conntest.PendingLimit(t, tlsHandshakes) })
}

// More devices than go-coap's default limit of 1024 pending handshakes
// (since v3.10.0) can be in a handshake at once, as after a server restart.
func TestMoreHandshakesThanDefaultPendingLimit(t *testing.T) {
	if testing.Short() {
		t.Skip("runs over 1024 handshakes at once per transport")
	}
	const n = 1024 + 128
	for name, run := range map[string]func(*testing.T, int, int, time.Duration) int{"dtls": dtlsHandshakes, "tls": tlsHandshakes} {
		t.Run(name, func(t *testing.T) {
			if ok := run(t, 0, n, 20*time.Second); ok != n {
				t.Fatalf("%d of %d handshakes completed", ok, n)
			}
		})
	}
}
