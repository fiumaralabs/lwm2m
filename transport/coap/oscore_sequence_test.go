package coap_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/security/oscore"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
	"github.com/fiumaralabs/lwm2m/transport/coap"
	"github.com/plgd-dev/go-coap/v3/message"
	"github.com/plgd-dev/go-coap/v3/message/codes"
	"github.com/plgd-dev/go-coap/v3/udp"
)

// Restart a real CoAP binding against the same database and inspect wire PIVs.
func TestOSCORESequenceSQLiteRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sequence.db")
	cp := oscore.Params{MasterSecret: []byte("0123456789abcdef"), SenderID: []byte("cli"), RecipientID: []byte("srv")}
	client, err := oscore.New(cp)
	if err != nil {
		t.Fatal(err)
	}
	var previous uint64
	for phase := 0; phase < 2; phase++ {
		t.Run(string(rune('A'+phase)), func(t *testing.T) {
			db, err := sqlite.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			srv := server.New(server.Config{})
			defer srv.Close()
			binding := coap.New(srv)
			addr, err := binding.ListenUDP("127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			p := cp.Reverse()
			p.SequenceStore = db
			p.SequenceReservation = 4
			if err := binding.EnableOSCORE().Put("client", p); err != nil {
				t.Fatal(err)
			}
			conn, err := udp.Dial(addr.String())
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			count := 3
			if phase == 1 {
				count = 1
			}
			for i := 0; i < count; i++ {
				tok, err := message.GetToken()
				if err != nil {
					t.Fatal(err)
				}
				request, x, err := client.ProtectRequest(message.Message{Code: codes.POST, Type: message.Confirmable, MessageID: -1, Token: tok, Options: message.Options{{ID: message.URIPath, Value: []byte("rd")}}})
				if err != nil {
					t.Fatal(err)
				}
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				m := conn.AcquireMessage(ctx)
				m.SetMessage(request)
				response, err := conn.Do(m)
				if err != nil {
					cancel()
					t.Fatal(err)
				}
				v, err := response.Options().GetBytes(oscore.OptionOSCORE)
				if err != nil {
					t.Fatal(err)
				}
				header, err := oscore.ParseHeader(v)
				if err != nil || len(header.PIV) == 0 {
					t.Fatalf("missing PIV: %x %v", v, err)
				}
				var n uint64
				for _, b := range header.PIV {
					n = n<<8 | uint64(b)
				}
				if (phase != 0 || i != 0) && n <= previous {
					t.Fatalf("PIV %d after %d", n, previous)
				}
				previous = n
				in := message.Message{Code: response.Code(), Options: response.Options(), Token: response.Token()}
				in.Payload, err = response.ReadBody()
				if err != nil {
					t.Fatal(err)
				}
				if _, err := client.UnprotectResponse(in, x); err != nil {
					t.Fatal(err)
				}
				conn.ReleaseMessage(response)
				cancel()
			}
			if err := binding.Close(); err != nil {
				t.Fatal(err)
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
		})
	}
}
