package conntest

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"math/big"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/internal/dtlscoap"
	"github.com/pion/dtls/v4"
	dtlsserver "github.com/plgd-dev/go-coap/v3/dtls/server"
	tcpserver "github.com/plgd-dev/go-coap/v3/tcp/server"
)

// barrier holds server-side handshakes until n clients are in one, or until
// wait has passed since the first.
type barrier struct {
	n    int
	wait time.Duration

	mu      sync.Mutex
	seen    map[string]bool
	arrived chan struct{} // one value per client
	open    chan struct{}
	once    sync.Once
}

func newBarrier(n int, wait time.Duration) *barrier {
	return &barrier{n: n, wait: wait, seen: map[string]bool{}, arrived: make(chan struct{}, n), open: make(chan struct{})}
}

func (b *barrier) arrive(client string) {
	b.mu.Lock()
	if len(b.seen) == 0 {
		time.AfterFunc(b.wait, b.release)
	}
	if !b.seen[client] {
		b.seen[client] = true
		b.arrived <- struct{}{}
	}
	if len(b.seen) == b.n {
		b.release()
	}
	b.mu.Unlock()
	<-b.open
}

func (b *barrier) release() { b.once.Do(func() { close(b.open) }) }

// handshaker is a client connection before its handshake.
type handshaker interface {
	net.Conn
	HandshakeContext(context.Context) error
}

// completed starts n handshakes, each once the server holds the one before, and
// returns how many succeeded. Starting them in a burst would overflow the
// listen backlog, and a DTLS client cancelled on its first flight could retry.
func completed(t *testing.T, b *barrier, dial func(i int) (handshaker, error)) int {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*b.wait)
	defer cancel()
	errs := make(chan error, b.n)
	for i := range b.n {
		c, err := dial(i)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
		go func() { errs <- c.HandshakeContext(ctx) }()
		select {
		case <-b.arrived:
		case <-b.open: // waited too long
		}
	}
	ok, first := 0, error(nil)
	for range b.n {
		if err := <-errs; err == nil {
			ok++
		} else if first == nil {
			first = err
		}
	}
	if first != nil {
		t.Logf("first failed handshake: %v", first)
	}
	return ok
}

// PendingLimit checks that a listener does not inherit go-coap's default limit
// of pending handshakes and that a limit of 2 set on it applies. run is
// DTLSHandshakes or TLSHandshakes for a listener with the given limit, 0 for
// the default. The caller must not run in parallel with other tests: go-coap's
// default is global.
func PendingLimit(t *testing.T, run func(t *testing.T, limit, n int, wait time.Duration) int) {
	t.Helper()
	d, c := dtlsserver.DefaultConfig.MaxPendingHandshakes, tcpserver.DefaultConfig.MaxPendingHandshakes
	dtlsserver.DefaultConfig.MaxPendingHandshakes, tcpserver.DefaultConfig.MaxPendingHandshakes = 2, 2
	ok := run(t, 0, 4, 5*time.Second)
	dtlsserver.DefaultConfig.MaxPendingHandshakes, tcpserver.DefaultConfig.MaxPendingHandshakes = d, c
	if ok != 4 {
		t.Errorf("default limit: %d of 4 handshakes completed", ok)
	}
	if ok := run(t, 2, 4, time.Second); ok == 4 {
		t.Error("limit 2: all 4 handshakes completed")
	}
}

// DTLSHandshakes starts a DTLS listener and returns how many of n clients
// complete a handshake while all n are in one at the same time. The server
// waits up to wait for the last one to arrive.
func DTLSHandshakes(t *testing.T, n int, wait time.Duration, listen func(addr string, opts ...dtls.ServerOption) (net.Addr, error)) int {
	t.Helper()
	key := []byte("0123456789abcdef")
	b := newBarrier(n, wait)
	addr, err := listen("127.0.0.1:0", dtlscoap.WithPSKLookup(func(id []byte) ([]byte, error) {
		b.arrive(string(id))
		return key, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	return completed(t, b, func(i int) (handshaker, error) {
		// Not dtls.Dial: its wildcard socket can get the listener's own port
		// (seen on macOS), and then the client talks to itself.
		pc, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			return nil, err
		}
		return dtls.Client(pc, addr, dtls.WithCipherSuites(dtlscoap.CipherSuites()[0]),
			dtlscoap.WithClientPSK(fmt.Appendf(nil, "client-%d", i), key))
	})
}

// TLSHandshakes is DTLSHandshakes for a TLS listener.
func TLSHandshakes(t *testing.T, n int, wait time.Duration, listen func(addr string, cfg *tls.Config) (net.Addr, error)) int {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	b := newBarrier(n, wait)
	addr, err := listen("127.0.0.1:0", &tls.Config{
		Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}},
		GetConfigForClient: func(h *tls.ClientHelloInfo) (*tls.Config, error) {
			b.arrive(h.Conn.RemoteAddr().String())
			return nil, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return completed(t, b, func(int) (handshaker, error) {
		c, err := net.Dial("tcp", addr.String())
		if err != nil {
			return nil, err
		}
		return tls.Client(c, &tls.Config{InsecureSkipVerify: true, NextProtos: []string{"coap"}}), nil
	})
}
