package dtlscoap

import (
	"bytes"
	"context"
	"errors"
	"net"
	"sync/atomic"
	"testing"
	"time"

	lwm2mdtls "github.com/fiumaralabs/lwm2m/security/dtls"
	"github.com/pion/dtls/v4"
	"github.com/pion/dtls/v4/pkg/crypto/ciphersuite"
	"github.com/pion/dtls/v4/pkg/crypto/clientcertificate"
	"github.com/pion/dtls/v4/pkg/protocol"
	"github.com/pion/dtls/v4/pkg/protocol/handshake"
)

// testPSKSuite is a PSK suite with a private-use ID over the record
// protection of security/dtls. pion refuses custom suites that replace a
// built-in one, so both ends of the test use it.
type testPSKSuite struct {
	ciphersuite.ConnectionSuite
	badFinished bool // change the verify_data of the Finished it seals
}

func (testPSKSuite) String() string                          { return "TEST-PSK-AES-128-CBC-SHA256" }
func (testPSKSuite) ID() ciphersuite.ID                      { return 0xFF01 }
func (testPSKSuite) CertificateType() clientcertificate.Type { return 0 }
func (testPSKSuite) ECC() bool                               { return false }
func (testPSKSuite) AuthenticationType() ciphersuite.AuthenticationType {
	return ciphersuite.AuthenticationTypePreSharedKey
}
func (testPSKSuite) KeyExchangeAlgorithm() ciphersuite.KeyExchangeAlgorithm {
	return ciphersuite.KeyExchangeAlgorithmPsk
}

func (s testPSKSuite) NewConnectionProtection(m ciphersuite.KeyMaterial) (ciphersuite.Protection, error) {
	p, err := s.ConnectionSuite.NewConnectionProtection(m)
	if err != nil || !s.badFinished {
		return p, err
	}
	return badFinishedProtection{p}, nil
}

type badFinishedProtection struct{ ciphersuite.Protection }

// Seal flips a bit of verify_data before the record is protected, so the
// record itself still authenticates.
func (p badFinishedProtection) Seal(rec ciphersuite.Record, plaintext []byte) ([]byte, error) {
	const finishedLen = 12 + 12 // handshake header, verify_data
	if len(plaintext) == finishedLen && plaintext[0] == byte(handshake.TypeFinished) {
		plaintext = bytes.Clone(plaintext)
		plaintext[finishedLen-1] ^= 1
	}
	return p.Protection.Seal(rec, plaintext)
}

func testPSKSuites(badFinished bool) dtls.Option {
	return dtls.WithCustomCipherSuites(func() []ciphersuite.Suite {
		return []ciphersuite.Suite{testPSKSuite{lwm2mdtls.Custom()[0].(ciphersuite.ConnectionSuite), badFinished}}
	})
}

// A client that does not prove the PSK in its Finished must not complete
// the handshake, nor leave a session that a later abbreviated handshake
// could resume (#503, #960).
func TestFailedHandshakeIsRejectedAndStoresNoSession(t *testing.T) {
	key := []byte("0123456789abcdef")
	for _, tc := range []struct {
		name        string
		clientKey   []byte
		badFinished bool
		wantOK      bool
	}{
		{name: "valid", clientKey: key, wantOK: true},
		{name: "wrong Finished", clientKey: key, badFinished: true},
		{name: "wrong PSK", clientKey: []byte("fedcba9876543210")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var lookups atomic.Int32
			sessions := NewSessionStore(time.Hour, 100, time.Now)
			l, err := Listen("udp", "127.0.0.1:0", Config{Options: []dtls.ServerOption{
				WithPSKLookup(func([]byte) ([]byte, error) { lookups.Add(1); return key, nil }),
				testPSKSuites(false),
				dtls.WithCipherSuites(testPSKSuite{}.ID()),
				dtls.WithMaxVersion(protocol.Version1_2),
				dtls.WithSessionStore(sessions),
			}})
			if err != nil {
				t.Fatal(err)
			}
			defer l.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()

			c, err := dtls.Dial("udp", l.Addr().(*net.UDPAddr),
				WithClientPSK([]byte("device"), tc.clientKey),
				testPSKSuites(tc.badFinished),
				dtls.WithCipherSuites(testPSKSuite{}.ID()),
				dtls.WithMaxVersion(protocol.Version1_2),
				dtls.WithFlightInterval(50*time.Millisecond))
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			clientDone := make(chan error, 1)
			go func() { clientDone <- c.HandshakeContext(ctx) }()

			sc, err := l.AcceptWithContext(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer sc.Close()
			serverErr := sc.(*Conn).HandshakeContext(ctx)
			clientErr := <-clientDone

			if lookups.Load() == 0 {
				t.Fatal("the server never looked up the PSK: the client's key exchange did not arrive")
			}
			sessions.mu.Lock()
			stored := len(sessions.m)
			sessions.mu.Unlock()
			if tc.wantOK {
				if serverErr != nil || clientErr != nil || stored != 1 {
					t.Fatalf("server: %v, client: %v, stored sessions: %d; want a handshake and one session", serverErr, clientErr, stored)
				}
				return
			}
			if serverErr == nil {
				t.Error("the server completed the handshake")
			}
			if clientErr == nil {
				t.Error("the client completed the handshake")
			}
			// A record that does not decrypt is dropped, so a wrong PSK ends in a
			// timeout. A wrong verify_data must be noticed.
			if tc.badFinished && errors.Is(serverErr, context.DeadlineExceeded) {
				t.Errorf("the server timed out instead of rejecting the Finished: %v", serverErr)
			}
			if stored != 0 {
				t.Errorf("%d sessions stored by a failed handshake, want 0", stored)
			}
		})
	}
}
