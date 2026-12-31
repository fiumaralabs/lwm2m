package fota_test

import (
	"net"
	"testing"

	"github.com/fiumaralabs/lwm2m/fota"
	"github.com/fiumaralabs/lwm2m/internal/conntest"
	"github.com/fiumaralabs/lwm2m/internal/dtlscoap"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/plgd-dev/go-coap/v3/mux"
	"github.com/plgd-dev/go-coap/v3/udp"
)

func TestFileServerNoConnectionLimit(t *testing.T) {
	fs := fota.NewFileServer()
	t.Cleanup(func() { _ = fs.Close() })
	key := []byte("0123456789abcdef")
	t.Run("udp", func(t *testing.T) {
		conntest.IgnoresDefaultLimit(t, fs.ListenUDP, func(a string) (mux.Conn, error) { return udp.Dial(a) })
	})
	t.Run("dtls", func(t *testing.T) {
		conntest.IgnoresDefaultLimit(t,
			func(a string) (net.Addr, error) {
				return fs.ListenDTLS(a, dtlscoap.WithPSKLookup(func([]byte) ([]byte, error) { return key, nil }))
			},
			func(a string) (mux.Conn, error) { return dtlscoap.Dial(a, testclient.PSKConfig("cap", key)) })
	})
}
