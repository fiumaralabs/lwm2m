package coapdo

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/plgd-dev/go-coap/v3/message"
	"github.com/plgd-dev/go-coap/v3/message/codes"
	"github.com/plgd-dev/go-coap/v3/options"
	"github.com/plgd-dev/go-coap/v3/udp"
	"github.com/plgd-dev/go-coap/v3/udp/client"
	"github.com/plgd-dev/go-coap/v3/udp/server"
)

// A request that is never acknowledged is sent 1 + MAX_RETRANSMIT (4) times
// and then fails (RFC 7252 §4.2). The limit is the listeners' default; the
// ACK timeout is shortened, which TestRequestRetransmissionBacksOff covers.
//
// Proves: COAP-01
func TestDoStopsAfterMaxRetransmit(t *testing.T) {
	peer, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close()
	cc, err := udp.Dial(peer.LocalAddr().String(),
		options.WithTransmission(1, 100*time.Millisecond, server.DefaultConfig.TransmissionMaxRetransmit))
	if err != nil {
		t.Fatal(err)
	}
	defer cc.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	m := cc.AcquireMessage(ctx)
	m.SetCode(codes.GET)
	m.SetType(message.Confirmable)
	m.SetToken(message.Token{1})
	if _, err := Do(cc, m); !errors.Is(err, client.ErrMessageNotAcknowledged) {
		t.Fatalf("got %v, want ErrMessageNotAcknowledged", err)
	}
	n, buf := 0, make([]byte, 100)
	for {
		_ = peer.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
		if _, _, err := peer.ReadFrom(buf); err != nil {
			break
		}
		n++
	}
	if n != 5 {
		t.Fatalf("sent %d times, want 5", n)
	}
}
