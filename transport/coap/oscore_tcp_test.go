package coap

import (
	"context"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/security/oscore"
	"github.com/plgd-dev/go-coap/v3/message/codes"
	"github.com/plgd-dev/go-coap/v3/tcp"
)

// An OSCORE request over TCP reaches the OSCORE layer, which answers an
// unknown security context with 4.01 (RFC 8613 §8.2). go-coap itself
// answers a critical option it does not know with 4.02.
func TestOSCOREOverTCPReachesLayer(t *testing.T) {
	h := newHarness(t)
	h.b.EnableOSCORE()
	addr, err := h.b.ListenTCP("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	cc, err := tcp.Dial(addr.String())
	if err != nil {
		t.Fatal(err)
	}
	defer cc.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := cc.NewPostRequest(ctx, "/", 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.SetOptionBytes(oscore.OptionOSCORE, []byte{0x09, 0x00, 'x'}) // Partial IV 0, kid "x"
	resp, err := cc.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Code() != codes.Unauthorized {
		t.Fatalf("got %v, want 4.01", resp.Code())
	}
}
