package coap

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/plgd-dev/go-coap/v3/message"
	"github.com/plgd-dev/go-coap/v3/message/codes"
	"github.com/plgd-dev/go-coap/v3/net/blockwise"
	"github.com/plgd-dev/go-coap/v3/options"
	"github.com/plgd-dev/go-coap/v3/udp"
)

func TestSingleBlockBodyPreserved(t *testing.T) {
	h := newHarness(t)
	cc, err := udp.Dial(h.addr, options.WithBlockwise(false, blockwise.SZX1024, time.Second))
	if err != nil {
		t.Fatal(err)
	}
	defer cc.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := cc.NewPostRequest(ctx, "/rd", message.AppLinkFormat, bytes.NewReader([]byte("</3/0>")))
	if err != nil {
		t.Fatal(err)
	}
	req.AddOptionString(message.URIQuery, "ep=single")
	req.AddOptionString(message.URIQuery, "lwm2m=1.1")
	req.AddOptionString(message.URIQuery, "lt=300")
	block, _ := blockwise.EncodeBlockOption(blockwise.SZX1024, 0, false)
	req.SetOptionUint32(message.Block1, block)
	resp, err := cc.Do(req)
	if err != nil || resp.Code() != codes.Created {
		t.Fatalf("registration: %v %v", resp, err)
	}
	registration, ok := h.srv.Store().ByEndpoint("single")
	if !ok || registration.RawLinks != "</3/0>" {
		t.Fatalf("registration body lost: %+v", registration)
	}
}
