package sqlite_test

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fiumaralabs/lwm2m/apiv1"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
)

type customFirmware struct {
	apiv1.FirmwareStore
	apiv1.FirmwareContentStore
}

func (s customFirmware) List(tenant string) []apiv1.Firmware {
	items := s.FirmwareStore.List(tenant)
	for i := range items {
		items[i].Size = 999 // Metadata is not necessarily the stored content size.
	}
	return items
}

func TestTenantUsageFirmwareStorage(t *testing.T) {
	for _, backend := range []string{"memory", "sqlite", "custom"} {
		t.Run(backend, func(t *testing.T) {
			var firmware apiv1.FirmwareStore = apiv1.NewMemoryFirmwareStore()
			if backend == "sqlite" {
				d, err := sqlite.Open(filepath.Join(t.TempDir(), "firmware.db"))
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					if err := d.Close(); err != nil {
						t.Error(err)
					}
				})
				firmware = d.Firmware()
			}
			if backend == "custom" {
				firmware = customFirmware{firmware, firmware.(apiv1.FirmwareContentStore)}
			}
			platform := "lwm_platform_test"
			admin := "lwm_admin_test"
			keys, err := apiv1.LoadKeys(strings.NewReader(fmt.Sprintf("key_platform sha256:%x platform\nkey_admin sha256:%x admin\n", sha256.Sum256([]byte(platform)), sha256.Sum256([]byte(admin)))))
			if err != nil {
				t.Fatal(err)
			}
			h := apiv1.New(apiv1.Options{Keys: keys, Firmware: firmware})
			request := func(method, path, token, body, contentType string, want int) *httptest.ResponseRecorder {
				t.Helper()
				r := httptest.NewRequest(method, path, strings.NewReader(body))
				r.Header.Set("Authorization", "Bearer "+token)
				if contentType != "" {
					r.Header.Set("Content-Type", contentType)
				}
				w := httptest.NewRecorder()
				h.ServeHTTP(w, r)
				if w.Code != want {
					t.Fatalf("%s %s: got %d, want %d: %s", method, path, w.Code, want, w.Body.String())
				}
				return w
			}
			request("POST", "/v1/tenants", platform, `{"id":"other","name":"Other"}`, "application/json", 201)
			w := request("POST", "/v1/firmware", admin, `{"name":"image","version":"1"}`, "application/json", 201)
			var artifact struct {
				ID string `json:"id"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &artifact); err != nil || artifact.ID == "" {
				t.Fatalf("artifact: %s (%v)", w.Body, err)
			}
			request("PUT", "/v1/firmware/"+artifact.ID+"/content", admin, "firmware", "application/octet-stream", 204)
			for _, tc := range []struct {
				tenant string
				want   int64
			}{{"default", 8}, {"other", 0}} {
				w := request("GET", "/v1/tenants/"+tc.tenant+"/usage", platform, "", "", 200)
				var result struct {
					Storage *struct {
						FirmwareBytes int64 `json:"firmwareBytes"`
					} `json:"storage"`
				}
				if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || result.Storage == nil || result.Storage.FirmwareBytes != tc.want {
					t.Errorf("%s usage: %s (%v), want %d bytes", tc.tenant, w.Body, err, tc.want)
				}
			}
		})
	}
}
