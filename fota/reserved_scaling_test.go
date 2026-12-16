package fota_test

import (
	"bytes"
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/fota"
	"github.com/plgd-dev/go-coap/v3/message"
	"github.com/plgd-dev/go-coap/v3/message/codes"
	"github.com/plgd-dev/go-coap/v3/net/blockwise"
	"github.com/plgd-dev/go-coap/v3/options"
	"github.com/plgd-dev/go-coap/v3/udp"
)

func TestReservedFirmwareBlockWorkScales(t *testing.T) {
	image := bytes.Repeat([]byte("firmware"), 4096)
	var fetched atomic.Int64
	fs := fota.NewFileServer()
	fs.ReservedContent = func(path string, off, size int64) ([]byte, int64, []byte, bool) {
		if path != "/fw/test" {
			return nil, 0, nil, false
		}
		end := min(off+size, int64(len(image)))
		data := append([]byte(nil), image[off:end]...)
		fetched.Add(int64(len(data)))
		return data, int64(len(image)), []byte("12345678"), true
	}
	t.Cleanup(func() { _ = fs.Close() })
	addr, err := fs.ListenUDP("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	cc, err := udp.Dial(addr.String(), options.WithBlockwise(false, blockwise.SZX1024, time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	defer cc.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var received []byte
	for n := int64(0); n < int64(len(image)/1024); n++ {
		m := cc.AcquireMessage(ctx)
		m.SetCode(codes.GET)
		m.SetType(message.Confirmable)
		token, _ := message.GetToken()
		m.SetToken(token)
		_ = m.SetPath("/fw/test")
		block, _ := blockwise.EncodeBlockOption(blockwise.SZX1024, n, false)
		m.SetOptionUint32(message.Block2, block)
		r, err := cc.Do(m)
		if err != nil {
			t.Fatal(err)
		}
		if r.Code() != codes.Content {
			t.Fatalf("block %d: %v", n, r.Code())
		}
		data, err := r.ReadBody()
		cc.ReleaseMessage(r)
		if err != nil {
			t.Fatal(err)
		}
		received = append(received, data...)
	}
	if !bytes.Equal(received, image) {
		t.Fatal("incorrect image")
	}
	if got := fetched.Load(); got > int64(len(image)*2) {
		t.Fatalf("retrieved %d bytes for %d-byte image", got, len(image))
	}
}
