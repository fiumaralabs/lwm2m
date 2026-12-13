package nidd

import (
	"context"
	"testing"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/internal/coapwire"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/plgd-dev/go-coap/v3/message"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

func FuzzDeliver(f *testing.F) {
	lf := lwm2m.FormatLinkFormat
	reg, err := coapwire.Marshal(coapwire.Frame{Type: message.Confirmable, MID: 3, Msg: server.Message{
		Code: codes.POST, Path: "/rd", Query: []string{"ep=nb1", "lt=3600", "lwm2m=1.2", "b=N"}, Token: []byte{5},
		Format: &lf, Payload: []byte("</3/0>,</3303/0>"),
	}})
	if err != nil {
		f.Fatal(err)
	}
	f.Add(reg)
	f.Add([]byte{})
	f.Add([]byte{0x40, 0x00, 0x00, 0x01}) // CoAP ping
	f.Fuzz(func(t *testing.T, data []byte) {
		const ue = "ue-17@iot.example.net"
		srv := server.New(server.Config{})
		defer srv.Close()
		b := New(Config{Server: srv})
		b.conns[ue] = coapwire.NewConn(coapwire.Config{
			Server: srv,
			Intercept: func(*server.Message) *server.Message {
				return &server.Message{Code: codes.Changed}
			},
			Send: func(context.Context, []byte) error { return nil },
		})
		// Invalid wire input is expected to return an error, not panic.
		_ = b.Deliver(context.Background(), ue, data)
	})
}
