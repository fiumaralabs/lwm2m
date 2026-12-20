package coap

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/server"
	piondtls "github.com/pion/dtls/v4"
)

type pausedPSKStore struct {
	server.SecurityStore
	lookup chan struct{}
	resume chan struct{}
}

func (s *pausedPSKStore) ByPSKIdentity(id string) (server.SecurityInfo, bool) {
	info, ok := s.SecurityStore.ByPSKIdentity(id)
	close(s.lookup)
	<-s.resume
	return info, ok
}

func TestInFlightPSKHandshakeRejectedAfterRotation(t *testing.T) {
	for _, remove := range []bool{false, true} {
		name := "put"
		if remove {
			name = "remove"
		}
		t.Run(name, func(t *testing.T) {
			backing := &pausedPSKStore{SecurityStore: server.NewMemorySecurityStore(), lookup: make(chan struct{}), resume: make(chan struct{})}
			defer func() {
				select {
				case <-backing.resume:
				default:
					close(backing.resume)
				}
			}()
			h := newHarness(t, func(cfg *server.Config) { cfg.Security = backing })
			key := []byte("0123456789abcdef")
			if err := h.srv.Security().Put(server.SecurityInfo{Endpoint: "device", PSKIdentity: "identity", PSKKey: key}); err != nil {
				t.Fatal(err)
			}
			addr, err := net.ResolveUDPAddr("udp", h.dtls)
			if err != nil {
				t.Fatal(err)
			}
			conn, err := piondtls.Dial("udp", addr, pskConfig("identity", key)...)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- conn.HandshakeContext(ctx) }()
			select {
			case <-backing.lookup:
			case err := <-done:
				t.Fatalf("handshake ended before PSK lookup: %v", err)
			case <-time.After(15 * time.Second):
				t.Fatal("PSK lookup did not start within 15 seconds")
			}
			if remove {
				if _, ok, err := h.srv.Security().Remove("device"); err != nil || !ok {
					t.Fatal("credential missing")
				}
			} else if err := h.srv.Security().Put(server.SecurityInfo{Endpoint: "device", PSKIdentity: "identity", PSKKey: []byte("fedcba9876543210")}); err != nil {
				t.Fatal(err)
			}
			close(backing.resume)
			// Match the original five-second observation window, starting only
			// after the paused lookup has been revoked and released.
			timer := time.NewTimer(5 * time.Second)
			defer timer.Stop()
			var handshakeErr error
			select {
			case handshakeErr = <-done:
			case <-timer.C:
				cancel()
				handshakeErr = <-done
			}
			if handshakeErr == nil {
				t.Fatal("handshake succeeded after revocation")
			}
		})
	}
}
