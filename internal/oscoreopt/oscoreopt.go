// Package oscoreopt makes go-coap hand OSCORE messages (RFC 8613) to our own
// OSCORE layer. Since v3.5.5 go-coap answers a request with a critical
// option it does not process itself, such as OSCORE, with 4.02 Bad Option.
package oscoreopt

import (
	"context"

	"github.com/fiumaralabs/lwm2m/security/oscore"
	"github.com/plgd-dev/go-coap/v3/message/pool"
	"github.com/plgd-dev/go-coap/v3/options"
	tcpClient "github.com/plgd-dev/go-coap/v3/tcp/client"
	udpClient "github.com/plgd-dev/go-coap/v3/udp/client"
)

// Client is options.WithOSCOREProxy for a UDP or DTLS client, which go-coap
// offers for servers only.
type Client struct{}

func (Client) UDPClientApply(cfg *udpClient.Config) { cfg.OSCOREProxy = true }

type tcpOption struct{}

// TCP is the counterpart of options.WithOSCOREProxy for a TCP server, which
// go-coap v3.10.0 lacks: it moves the OSCORE option of a request into the
// message's context before go-coap looks for unknown critical options. The
// handler must call Restore first.
func TCP() options.WithRequestMonitorOpt[tcpClient.RequestMonitorFunc] {
	return options.WithRequestMonitor(func(_ *tcpClient.Conn, m *pool.Message) (bool, error) {
		if v, err := m.GetOptionBytes(oscore.OptionOSCORE); err == nil && m.Code() < 32 {
			m.Remove(oscore.OptionOSCORE)
			m.SetContext(context.WithValue(m.Context(), tcpOption{}, append([]byte{}, v...)))
		}
		return false, nil
	})
}

// Restore puts back the option taken off by TCP.
func Restore(m *pool.Message) {
	if v, ok := m.Context().Value(tcpOption{}).([]byte); ok {
		m.SetOptionBytes(oscore.OptionOSCORE, v)
	}
}
