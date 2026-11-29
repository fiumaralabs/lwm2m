package apiv1

import (
	"crypto/sha256"
	"strings"
	"testing"

	"github.com/fiumaralabs/lwm2m/server"
)

func TestOSCORECredentialValidation(t *testing.T) {
	s := server.New(server.Config{})
	defer s.Close()
	keys := Keys{entries: map[string]credential{"test": {hash: sha256.Sum256([]byte("lwm_test_secret")), scopes: ",devices:read,devices:write,credentials:write,", tenant: "default"}}}
	h := New(Options{Keys: keys, Server: s})
	if w := deviceRequest(h, "POST", "/v1/devices", `{"endpoint":"a"}`); w.Code != 201 {
		t.Fatal(w.Code, w.Body.String())
	}
	for _, body := range []string{
		`{"oscore":{}}`,
		`{"oscore":{"masterSecret":"hex:zz"}}`,
		`{"oscore":{"masterSecret":"hex:01","senderId":"hex:0102030405060708"}}`,
		`{"oscore":{"masterSecret":"hex:01","aeadAlgorithm":999}}`,
		`{"oscore":{"masterSecret":"hex:01","hmacAlgorithm":999}}`,
	} {
		t.Run(body, func(t *testing.T) {
			w := deviceRequest(h, "PUT", "/v1/devices/a/credentials", body)
			if w.Code != 400 || !strings.Contains(w.Body.String(), "invalid_credential") {
				t.Fatalf("%d %s", w.Code, w.Body.String())
			}
		})
	}
	// A valid context remains unsupported until storage and lifecycle wiring land.
	w := deviceRequest(h, "PUT", "/v1/devices/a/credentials", `{"oscore":{"masterSecret":"base64:AQ==","senderId":"hex:01","recipientId":"hex:02","masterSalt":"hex:03"}}`)
	if w.Code != 501 || !strings.Contains(w.Body.String(), "security_mode_unsupported") {
		t.Fatalf("valid OSCORE: %d %s", w.Code, w.Body.String())
	}
}

func TestOSCORECredentialLifecycle(t *testing.T) {
	t.Skip("pending API credential-store integration")
	s := server.New(server.Config{})
	defer s.Close()
	keys := Keys{entries: map[string]credential{"test": {hash: sha256.Sum256([]byte("lwm_test_secret")), scopes: ",devices:read,devices:write,credentials:write,", tenant: "default"}}}
	h := New(Options{Keys: keys, Server: s})
	for _, ep := range []string{"a", "b"} {
		if w := deviceRequest(h, "POST", "/v1/devices", `{"endpoint":"`+ep+`"}`); w.Code != 201 {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	body := `{"oscore":{"masterSecret":"hex:01020304","senderId":"hex:01","recipientId":"hex:02","masterSalt":"hex:03"}}`
	if w := deviceRequest(h, "PUT", "/v1/devices/a/credentials", body); w.Code != 201 {
		t.Fatalf("first PUT: %d %s", w.Code, w.Body.String())
	}
	if w := deviceRequest(h, "GET", "/v1/devices/a/credentials", ""); w.Code != 200 || strings.Contains(w.Body.String(), "masterSecret") || strings.Contains(w.Body.String(), "masterSalt") {
		t.Fatalf("GET: %d %s", w.Code, w.Body.String())
	}
	if w := deviceRequest(h, "PUT", "/v1/devices/b/credentials", body); w.Code != 409 {
		t.Fatalf("duplicate PUT: %d %s", w.Code, w.Body.String())
	}
	if w := deviceRequest(h, "DELETE", "/v1/devices/a/credentials", ""); w.Code != 204 {
		t.Fatalf("DELETE: %d %s", w.Code, w.Body.String())
	}
}
