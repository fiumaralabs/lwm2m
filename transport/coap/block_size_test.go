package coap

import (
	"bytes"
	"context"
	"io"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/server"
	"github.com/plgd-dev/go-coap/v3/message"
	"github.com/plgd-dev/go-coap/v3/message/codes"
	"github.com/plgd-dev/go-coap/v3/mux"
	"github.com/plgd-dev/go-coap/v3/net/blockwise"
	"github.com/plgd-dev/go-coap/v3/options"
	"github.com/plgd-dev/go-coap/v3/udp"
)

func TestBlock2ConfiguredSize(t *testing.T) {
	s := server.New(server.Config{BlockSize: 256})
	defer s.Close()
	b := New(s)
	defer b.Close()
	payload := bytes.Repeat([]byte("a"), 600)
	if err := b.router.Handle("/test", mux.HandlerFunc(func(w mux.ResponseWriter, r *mux.Message) {
		_ = w.SetResponse(codes.Content, message.AppOctets, bytes.NewReader(payload))
	})); err != nil {
		t.Fatal(err)
	}
	addr, err := b.ListenUDP("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	cc, err := udp.Dial(addr.String(), options.WithBlockwise(false, blockwise.SZX1024, time.Second))
	if err != nil {
		t.Fatal(err)
	}
	defer cc.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var received []byte
	for index, wantLen := range []int{256, 256, 88} {
		req, err := cc.NewGetRequest(ctx, "/test")
		if err != nil {
			t.Fatal(err)
		}
		if index > 0 {
			block, err := blockwise.EncodeBlockOption(blockwise.SZX256, int64(index), false)
			if err != nil {
				t.Fatal(err)
			}
			req.SetOptionUint32(message.Block2, block)
		}
		resp, err := cc.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		option, err := resp.GetOptionUint32(message.Block2)
		if err != nil {
			t.Fatal(err)
		}
		szx, num, more, err := blockwise.DecodeBlockOption(option)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body())
		if err != nil {
			t.Fatal(err)
		}
		cc.ReleaseMessage(resp)
		if szx != blockwise.SZX256 || num != int64(index) || more != (index < 2) || len(body) != wantLen {
			t.Fatalf("block %d: szx=%v num=%d more=%v bytes=%d; want %d", index, szx, num, more, len(body), wantLen)
		}
		received = append(received, body...)
	}
	if !bytes.Equal(received, payload) {
		t.Fatal("reassembled payload differs")
	}
}
