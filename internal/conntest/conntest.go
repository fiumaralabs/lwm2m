// Package conntest checks that CoAP listeners do not inherit go-coap's
// default limits of connections and pending handshakes.
package conntest

import (
	"context"
	"net"
	"testing"
	"time"

	dtlsserver "github.com/plgd-dev/go-coap/v3/dtls/server"
	"github.com/plgd-dev/go-coap/v3/mux"
	tcpserver "github.com/plgd-dev/go-coap/v3/tcp/server"
	udpserver "github.com/plgd-dev/go-coap/v3/udp/server"
)

// IgnoresDefaultLimit lowers go-coap's default limit from 4096 connections to
// 2 and fails t unless a listener started by listen serves 4 at once. The
// caller must not run in parallel with other tests: the default is global.
func IgnoresDefaultLimit(t *testing.T, listen func(addr string) (net.Addr, error), dial func(addr string) (mux.Conn, error)) {
	t.Helper()
	u, d, c := udpserver.DefaultConfig.MaxConnections, dtlsserver.DefaultConfig.MaxConnections, tcpserver.DefaultConfig.MaxConnections
	udpserver.DefaultConfig.MaxConnections, dtlsserver.DefaultConfig.MaxConnections, tcpserver.DefaultConfig.MaxConnections = 2, 2, 2
	defer func() {
		udpserver.DefaultConfig.MaxConnections, dtlsserver.DefaultConfig.MaxConnections, tcpserver.DefaultConfig.MaxConnections = u, d, c
	}()
	addr, err := listen("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	for i := range 4 {
		cc, err := dial(addr.String())
		if err != nil {
			t.Fatalf("connection %d: %v", i+1, err)
		}
		defer cc.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, err = cc.Get(ctx, "/none") // any response will do
		cancel()
		if err != nil {
			t.Fatalf("connection %d is not served: %v", i+1, err)
		}
	}
}
