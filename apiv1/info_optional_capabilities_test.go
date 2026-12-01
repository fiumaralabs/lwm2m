package apiv1

import (
	"encoding/json"
	"net/http/httptest"
	"testing"
)

func TestInfoOptionalCapabilityDependencies(t *testing.T) {
	for _, tc := range []struct {
		name      string
		configure func(*Options)
	}{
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
				if value, ok := got.Capabilities[tc.name]; !ok || value != wired {
					t.Errorf("wired=%v capabilities=%v", wired, got.Capabilities)
				}
				if wired && tc.name != "firmware" {
					o.Capabilities[tc.name] = false
					w = httptest.NewRecorder()
					o.info(w, httptest.NewRequest("GET", "/v1/info", nil))
					if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
						t.Fatal(err)
					}
					if got.Capabilities[tc.name] {
						t.Errorf("unwired transport advertised: %v", got.Capabilities)
					}
				}
			}
		})
	}
}
