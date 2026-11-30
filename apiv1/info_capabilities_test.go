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
		{"est", func(o *Options) { o.ESTConfigs = NewMemoryESTConfigStore() }},
		{"bootstrap", func(o *Options) {
			o.BootstrapCredentials = NewMemoryBootstrapCredentialStore()
			o.BootstrapConfigs = NewMemoryBootstrapConfigStore()
		}},
		{"firmware", func(o *Options) { o.Firmware = NewMemoryFirmwareStore() }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, wired := range []bool{false, true} {
				o := Options{Capabilities: map[string]bool{tc.name: true}}
				if wired {
					tc.configure(&o)
				}
				w := httptest.NewRecorder()
				o.info(w, httptest.NewRequest("GET", "/v1/info", nil))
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
