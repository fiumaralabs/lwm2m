package bootstrap

import (
	"crypto/tls"
	"net"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/internal/conntest"
	piondtls "github.com/pion/dtls/v4"
)

func TestPendingHandshakeLimit(t *testing.T) {
	newServer := func(t *testing.T, limit int) *Server {
		s := New(Config{MaxPendingHandshakes: limit})
		t.Cleanup(func() { _ = s.Close() })
		return s
	}
	t.Run("dtls", func(t *testing.T) {
		conntest.PendingLimit(t, func(t *testing.T, limit, n int, wait time.Duration) int {
			s := newServer(t, limit)
			return conntest.DTLSHandshakes(t, n, wait, func(a string, opts ...piondtls.ServerOption) (net.Addr, error) {
				return s.ListenDTLS(a, DTLSConfig{Options: opts})
			})
		})
	})
	t.Run("tls", func(t *testing.T) {
		conntest.PendingLimit(t, func(t *testing.T, limit, n int, wait time.Duration) int {
			s := newServer(t, limit)
			return conntest.TLSHandshakes(t, n, wait, func(a string, cfg *tls.Config) (net.Addr, error) { return s.ListenTLS(a, cfg) })
		})
	})
}
