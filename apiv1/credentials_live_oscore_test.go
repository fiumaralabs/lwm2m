package apiv1

import (
	"crypto/sha256"
	"testing"

	"github.com/fiumaralabs/lwm2m/security/oscore"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/transport/coap"
)

func TestCredentialMutationInvalidatesLiveOSCORE(t *testing.T) {
	for _, mutation := range []string{"credential-delete", "credential-put", "device-delete"} {
		t.Run(mutation, func(t *testing.T) {
			s := server.New(server.Config{})
			defer s.Close()
			b := coap.New(s)
			defer b.Close()
			live := b.EnableOSCORE()
			keys := Keys{entries: map[string]credential{"test": {hash: sha256.Sum256([]byte("lwm_test_secret")), scopes: ",devices:read,devices:write,credentials:write,", tenant: "default"}}}
			h := New(Options{Keys: keys, Server: s, InvalidateOSCORE: func(ep string) { live.Remove(ep) }})
			if w := deviceRequest(h, "POST", "/v1/devices", `{"endpoint":"pump"}`); w.Code != 201 {
				t.Fatal(w.Code, w.Body.String())
			}
			body := `{"oscore":{"masterSecret":"hex:01020304","senderId":"hex:01","recipientId":"hex:02"}}`
			if w := deviceRequest(h, "PUT", "/v1/devices/pump/credentials", body); w.Code != 201 {
				t.Fatal(w.Code, w.Body.String())
			}
			if err := live.Put("pump", oscore.Params{MasterSecret: []byte{1, 2, 3, 4}, SenderID: []byte{1}, RecipientID: []byte{2}}); err != nil {
				t.Fatal(err)
			}
			var method, path, input string
			want := 204
			switch mutation {
			case "credential-delete":
				method, path = "DELETE", "/v1/devices/pump/credentials"
			case "credential-put":
				method, path, input, want = "PUT", "/v1/devices/pump/credentials", body, 200
			case "device-delete":
				method, path = "DELETE", "/v1/devices/pump"
			}
			if w := deviceRequest(h, method, path, input); w.Code != want {
				t.Fatal(w.Code, w.Body.String())
			}
			if _, ok := live.Context("pump"); ok {
				t.Fatal("mutated credential remains usable in live transport")
			}
		})
	}
}
