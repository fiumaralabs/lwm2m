package apiv1

import (
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/fiumaralabs/lwm2m/store/memory"
)

func TestInfoCapabilitiesFollowWiring(t *testing.T) {
	for _, tc := range []struct {
		name      string
		configure func(*Options)
	}{
		{"oscore", func(o *Options) { o.OSCORECredentials = &memory.OSCORECredentials{} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, wired := range []bool{false, true} {
				o := Options{Keys: deviceKeys(), Capabilities: map[string]bool{tc.name: true}}
				if wired {
					tc.configure(&o)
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
				if v, ok := got.Capabilities[tc.name]; !ok || v != wired {
					t.Errorf("%s wired=%t got=%v", tc.name, wired, got.Capabilities)
				}
			}
		})
	}
}
