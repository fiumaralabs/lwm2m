package apiv1

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/fiumaralabs/lwm2m/server"
)

func TestOperationCreatingRequestID(t *testing.T) {
	keys := deviceKeys()
	entry := keys.entries["test"]
	entry.scopes += "operations:write,operations:read,"
	keys.entries["test"] = entry
	srv := server.New(server.Config{})
	defer srv.Close()
	h := New(Options{Keys: keys, Server: srv})
	if w := deviceRequest(h, "POST", "/v1/devices", `{"endpoint":"pump"}`); w.Code != 201 {
		t.Fatalf("device: %d %s", w.Code, w.Body.String())
	}
	for _, supplied := range []string{"abc-123", "bad id"} {
		t.Run(supplied, func(t *testing.T) {
			r := httptest.NewRequest("POST", "/v1/devices/pump/operations", strings.NewReader(`{"type":"read","paths":["/3/0/0"]}`))
			r.Header.Set("Authorization", "Bearer lwm_test_secret")
			r.Header.Set("X-Request-Id", supplied)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != 202 {
				t.Fatalf("post: %d %s", w.Code, w.Body.String())
			}
			want := w.Header().Get("X-Request-Id")
			if want == "" || (supplied == "abc-123" && want != supplied) || (supplied != "abc-123" && want == supplied) {
				t.Fatalf("response request id: %q", want)
			}
			got := deviceRequest(h, "GET", w.Header().Get("Location"), "")
			var body map[string]any
			if err := json.Unmarshal(got.Body.Bytes(), &body); err != nil || got.Code != 200 {
				t.Fatalf("get: %d %s %v", got.Code, got.Body.String(), err)
			}
			if body["requestId"] != want {
				t.Fatalf("requestId = %v, want %q", body["requestId"], want)
			}
		})
	}
}
