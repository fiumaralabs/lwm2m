package coap

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/server"
	"github.com/plgd-dev/go-coap/v3/message"
	"github.com/plgd-dev/go-coap/v3/message/codes"
	"github.com/plgd-dev/go-coap/v3/net/blockwise"
	"github.com/plgd-dev/go-coap/v3/options"
	"github.com/plgd-dev/go-coap/v3/udp"
)

func TestBlock1BodyCaps(t *testing.T) {
	for _, tc := range []struct {
		name        string
		limit, size int
		reject      bool
	}{
		{"default", 0, (1 << 20) + 1, true},
		{"default_exact", 0, 1 << 20, false},
		{"lowered", 1024, 1025, true},
		{"lowered_exact", 1024, 1024, false},
		{"single_block", 32, 33, true},
		{"raised", 2 << 20, (1 << 20) + 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := server.New(server.Config{})
			defer s.Close()
			var opts []Option
			if tc.limit != 0 {
				opts = append(opts, WithMaxBlock1Body(tc.limit))
			}
			b := New(s, opts...)
			defer b.Close()
			addr, err := b.ListenUDP("127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			cc, err := udp.Dial(addr.String(), options.WithBlockwise(false, blockwise.SZX1024, time.Second))
			if err != nil {
				t.Fatal(err)
			}
			defer cc.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
			defer cancel()
			for offset := 0; offset < tc.size; offset += 1024 {
				end := min(offset+1024, tc.size)
				more := end < tc.size
				blk, _ := blockwise.EncodeBlockOption(blockwise.SZX1024, int64(offset/1024), more)
				req, err := cc.NewPostRequest(ctx, "/missing", message.TextPlain, bytes.NewReader(make([]byte, end-offset)))
				if err != nil {
					t.Fatal(err)
				}
				req.SetOptionUint32(message.Block1, blk)
				resp, err := cc.Do(req)
				if err != nil {
					t.Fatalf("offset %d: %v", offset, err)
				}
				if more && resp.Code() != codes.Continue {
					t.Fatalf("offset %d: got %v", offset, resp.Code())
				}
				if !more {
					if tc.reject {
						if resp.Code() != codes.RequestEntityTooLarge {
							t.Fatalf("got %v, want 4.13", resp.Code())
						}
						size, err := resp.GetOptionUint32(message.Size1)
						want := tc.limit
						if want == 0 {
							want = 1 << 20
						}
						if err != nil || size != uint32(want) {
							t.Fatalf("Size1=%d, %v, want %d", size, err, want)
						}
					} else if resp.Code() != codes.NotFound {
						t.Fatalf("got %v, want handler's 4.04", resp.Code())
					}
				}
			}
		})
	}
}
