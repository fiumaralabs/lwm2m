package coap_test

import (
	"context"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/internal/dtlscoap"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/fiumaralabs/lwm2m/transport/coap"
	"github.com/plgd-dev/go-coap/v3/message"
	"github.com/plgd-dev/go-coap/v3/message/codes"
	"github.com/plgd-dev/go-coap/v3/mux"
	"github.com/plgd-dev/go-coap/v3/udp"
)

func TestDTLSMountIsNotVisibleOnUDP(t *testing.T) {
	srv := server.New(server.Config{})
	defer srv.Close()
	key := []byte("0123456789abcdef")
	if err := srv.Security().Put(server.SecurityInfo{Endpoint: "device", PSKIdentity: "id", PSKKey: key}); err != nil {
		t.Fatal(err)
	}
	b := coap.New(srv)
	defer b.Close()
	if err := b.MountDTLS("/.well-known/est/crts", mux.HandlerFunc(func(w mux.ResponseWriter, _ *mux.Message) { _ = w.SetResponse(codes.Content, message.TextPlain, nil) })); err != nil {
		t.Fatal(err)
	}
	dc, err := b.DTLSConfig(coap.CertificateModes{})
	if err != nil {
		t.Fatal(err)
	}
	da, err := b.ListenDTLS("127.0.0.1:0", dc)
	if err != nil {
		t.Fatal(err)
	}
	ua, err := b.ListenUDP("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	secure, err := dtlscoap.Dial(da.String(), testclient.PSKConfig("id", key))
	if err != nil {
		t.Fatal(err)
	}
	defer secure.Close()
	plain, err := udp.Dial(ua.String())
	if err != nil {
		t.Fatal(err)
	}
	defer plain.Close()
	for _, tc := range []struct {
		name string
		get  func(context.Context, string) (codes.Code, error)
		want codes.Code
	}{
		{"DTLS", func(ctx context.Context, p string) (codes.Code, error) {
			r, e := secure.Get(ctx, p)
			if e != nil {
				return 0, e
			}
			defer secure.ReleaseMessage(r)
			return r.Code(), nil
		}, codes.Content},
		{"UDP", func(ctx context.Context, p string) (codes.Code, error) {
			r, e := plain.Get(ctx, p)
			if e != nil {
				return 0, e
			}
			defer plain.ReleaseMessage(r)
			return r.Code(), nil
		}, codes.NotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			got, err := tc.get(ctx, "/.well-known/est/crts")
			if err != nil || got != tc.want {
				t.Fatalf("got %v, %v; want %v", got, err, tc.want)
			}
		})
	}
}
