package dtlscoap

import (
	"bytes"
	"context"
	"io"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pion/dtls/v4"
	"github.com/pion/dtls/v4/pkg/crypto/ciphersuite"
	"github.com/pion/dtls/v4/pkg/protocol"
)

func TestResumedPSKReportsIdentityToHandshakeCallback(t *testing.T) {
	key := []byte("0123456789abcdef")
	var lookups atomic.Int32
	serverSessions := NewSessionStore(time.Hour, 100, time.Now)
	cfg := Config{Options: []dtls.ServerOption{
		WithPSKLookup(func([]byte) ([]byte, error) { lookups.Add(1); return key, nil }),
		dtls.WithCipherSuites(ciphersuite.TLS_PSK_WITH_AES_128_CCM_8),
		dtls.WithMaxVersion(protocol.Version1_2),
		dtls.WithSessionStore(serverSessions),
	}}
	identities := make(chan string, 2)
	cfg.OnHandshake = func(_ io.Closer, identity string) { identities <- identity }
	l, err := Listen("udp", "127.0.0.1:0", cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	errs := make(chan error, 2)
	go func() {
		for i := 0; i < 2; i++ {
			c, err := l.AcceptWithContext(ctx)
			if err == nil {
				err = c.(*Conn).HandshakeContext(ctx)
			}
			errs <- err
			if err != nil {
				return
			}
		}
	}()
	sessions := &testSessions{m: make(map[string]dtls.Session)}
	var sessionIDs [2][]byte
	for i := 0; i < 2; i++ {
		c, err := dtls.Dial("udp", l.Addr().(*net.UDPAddr), WithClientPSK([]byte("device-id"), key), dtls.WithCipherSuites(ciphersuite.TLS_PSK_WITH_AES_128_CCM_8), dtls.WithMaxVersion(protocol.Version1_2), dtls.WithSessionStore(sessions))
		if err != nil {
			t.Fatal(err)
		}
		if err := c.HandshakeContext(ctx); err != nil {
			t.Fatal(err)
		}
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
		if got := <-identities; got != "device-id" {
			t.Fatalf("handshake %d identity = %q, want device-id", i, got)
		}
		st, _ := c.ConnectionState()
		sessionIDs[i] = st.SessionID
		_ = c.Close()
	}
	if len(sessionIDs[0]) == 0 || !bytes.Equal(sessionIDs[0], sessionIDs[1]) {
		t.Fatalf("session IDs %x, %x; want one full handshake followed by resumption", sessionIDs[0], sessionIDs[1])
	}
	// pion checks that the identity still has the same key before it resumes.
	if got := lookups.Load(); got != 2 {
		t.Fatalf("PSK lookups = %d, want one per handshake", got)
	}
}
