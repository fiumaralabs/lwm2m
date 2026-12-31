package bootstrap

import (
	"net"
	"testing"

	"github.com/fiumaralabs/lwm2m/internal/conntest"
	"github.com/fiumaralabs/lwm2m/internal/dtlscoap"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/plgd-dev/go-coap/v3/mux"
	"github.com/plgd-dev/go-coap/v3/tcp"
	"github.com/plgd-dev/go-coap/v3/udp"
)

func TestNoConnectionLimit(t *testing.T) {
	s := New(Config{})
	t.Cleanup(func() { _ = s.Close() })
	if err := s.Security().Put(server.SecurityInfo{Endpoint: "cap", PSKIdentity: "cap", PSKKey: []byte(bsKey)}); err != nil {
		t.Fatal(err)
	}
	t.Run("udp", func(t *testing.T) {
		conntest.IgnoresDefaultLimit(t, s.ListenUDP, func(a string) (mux.Conn, error) { return udp.Dial(a) })
	})
	t.Run("dtls", func(t *testing.T) {
		conntest.IgnoresDefaultLimit(t,
			func(a string) (net.Addr, error) { return s.ListenDTLS(a, DTLSConfig{}) },
			func(a string) (mux.Conn, error) { return dtlscoap.Dial(a, testclient.PSKConfig("cap", []byte(bsKey))) })
	})
	t.Run("tcp", func(t *testing.T) {
		conntest.IgnoresDefaultLimit(t,
			func(a string) (net.Addr, error) { return s.ListenTLS(a, nil) },
			func(a string) (mux.Conn, error) { return tcp.Dial(a) })
	})
}
