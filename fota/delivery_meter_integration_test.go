package fota_test

import (
	"context"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/apiv1"
	"github.com/fiumaralabs/lwm2m/fota"
	"github.com/plgd-dev/go-coap/v3/message"
	"github.com/plgd-dev/go-coap/v3/message/codes"
	"github.com/plgd-dev/go-coap/v3/net/blockwise"
	"github.com/plgd-dev/go-coap/v3/options"
	"github.com/plgd-dev/go-coap/v3/udp"
)

func TestCoAPDeliveryMeter(t *testing.T) {
	for _, tc := range []struct {
		name   string
		blocks []int64
		want   int64
	}{
		{"out of order", []int64{0, 0, 2, 2, 1, 1}, 48},
		{"late zero and retransmitted final block", []int64{2, 0, 2, 1}, 48},
		{"late zero retransmission", []int64{0, 1, 0}, 32},
	} {
		t.Run(tc.name, func(t *testing.T) {
			owners := apiv1.NewMemoryFirmwareStore()
			if err := owners.Create("a", apiv1.Firmware{ID: "a"}); err != nil {
				t.Fatal(err)
			}
			delivery := owners.(apiv1.FirmwareDeliveryStore)
			server := fota.NewFileServer()
			server.SetDeliveryMeter(owners, delivery.AddFirmwareDelivery)
			server.Add("/fw/a", make([]byte, 48))
			addr, err := server.ListenUDP("127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = server.Close() })
			cc, err := udp.Dial(addr.String(), options.WithBlockwise(false, blockwise.SZX1024, time.Minute))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = cc.Close() })
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			for _, num := range tc.blocks {
				m := cc.AcquireMessage(ctx)
				m.SetCode(codes.GET)
				m.SetType(message.Confirmable)
				token, _ := message.GetToken()
				m.SetToken(token)
				_ = m.SetPath("/fw/a")
				b, _ := blockwise.EncodeBlockOption(blockwise.SZX16, num, false)
				m.SetOptionUint32(message.Block2, b)
				r, err := cc.Do(m)
				if err != nil {
					t.Fatal(err)
				}
				if r.Code() != codes.Content {
					t.Fatalf("code %s", r.Code())
				}
				cc.ReleaseMessage(r)
			}
			if got := delivery.FirmwareDelivery("a")[time.Now().UTC().Format(time.DateOnly)]; got != tc.want {
				t.Fatalf("got %d bytes want %d", got, tc.want)
			}
		})
	}
}
