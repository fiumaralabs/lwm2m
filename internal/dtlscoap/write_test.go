package dtlscoap

import (
	"context"
	"errors"
	"net"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pion/dtls/v4"
	"github.com/pion/dtls/v4/pkg/crypto/selfsign"
	"github.com/pion/dtls/v4/pkg/protocol"
	"github.com/pion/transport/v5/deadline"
)

// stallingConn is a socket whose writes can be made to block.
type stallingConn struct {
	*net.UDPConn
	stalled atomic.Bool
	wd      *deadline.Deadline
}

func (c *stallingConn) SetWriteDeadline(t time.Time) error { c.wd.Set(t); return nil }

func (c *stallingConn) WriteTo(b []byte, a net.Addr) (int, error) {
	if c.stalled.Load() {
		<-c.wd.Done()
		return 0, os.ErrDeadlineExceeded
	}
	return c.UDPConn.WriteTo(b, a)
}

// A deadline set from outside, which is how go-coap interrupts a write, does
// not stop one, but a write that blocks still times out.
func TestWriteDeadline(t *testing.T) {
	cert, err := selfsign.GenerateSelfSigned()
	if err != nil {
		t.Fatal(err)
	}
	for name, version := range map[string]protocol.Version{"1.2": protocol.Version1_2, "1.3": protocol.Version1_3} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var socks [2]*net.UDPConn
			var err error
			for i := range socks {
				if socks[i], err = net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)}); err != nil {
					t.Fatal(err)
				}
				defer socks[i].Close()
			}
			sock := &stallingConn{UDPConn: socks[0], wd: deadline.New()}
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			sc, err := dtls.Server(sock, socks[1].LocalAddr(), dtls.WithCertificates(cert), dtls.WithMaxVersion(version))
			if err != nil {
				t.Fatal(err)
			}
			cc, err := dtls.Client(socks[1], socks[0].LocalAddr(), dtls.WithInsecureSkipVerify(true), dtls.WithMinVersion(version), dtls.WithMaxVersion(version))
			if err != nil {
				t.Fatal(err)
			}
			hs := make(chan error, 1)
			go func() { hs <- cc.HandshakeContext(ctx) }()
			if err := errors.Join(sc.HandshakeContext(ctx), <-hs); err != nil {
				t.Fatal(err)
			}
			c := &Conn{Conn: sc}
			if err := c.SetWriteDeadline(time.Now()); err != nil {
				t.Fatal(err)
			}
			if _, err := c.Write([]byte("x")); err != nil {
				t.Errorf("write after its request ended: %v", err)
			}
			sock.stalled.Store(true)
			start := time.Now()
			_, err = c.Write([]byte("x"))
			var netErr net.Error
			if took := time.Since(start); !errors.As(err, &netErr) || !netErr.Timeout() || took < writeTimeout-time.Second || took > writeTimeout+3*time.Second {
				t.Errorf("blocked write: %v after %v, want a timeout after %v", err, took, writeTimeout)
			}
			sock.stalled.Store(false)
			_ = cc.Close()
			_ = sc.Close()
		})
	}
}
