package apiv1

import (
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/fiumaralabs/lwm2m/store/memory"
)

func TestInfoOSCORERequiresStoreAndTransport(t *testing.T) {
	for _, tc := range []struct {
		name                   string
		store, transport, want bool
	}{
		{"neither", false, false, false},
		{"store only", true, false, false},
		{"transport only", false, true, false},
		{"fully wired", true, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := Options{Keys: deviceKeys(), Capabilities: map[string]bool{"oscore": tc.transport}}
			if tc.store {
				o.OSCORECredentials = &memory.OSCORECredentials{}
			}
			w := httptest.NewRecorder()
			r := httptest.NewRequest("GET", "/v1/info", nil)
			r.Header.Set("Authorization", "Bearer lwm_test_secret")
			New(o).ServeHTTP(w, r)
			if w.Code != 200 {
				t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
			}
			var got struct {
				Capabilities map[string]bool `json:"capabilities"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			if v, ok := got.Capabilities["oscore"]; !ok || v != tc.want {
				t.Errorf("oscore got=%v want=%t", got.Capabilities, tc.want)
			}
		})
	}
}
