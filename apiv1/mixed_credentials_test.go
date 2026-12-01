package apiv1_test

import (
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fiumaralabs/lwm2m/apiv1"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store"
	"github.com/fiumaralabs/lwm2m/store/memory"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
)

// A rejected mixed write must leave neither half of the proposed set behind.
func TestMixedCredentialDuplicatePSKDoesNotWriteOSCORE(t *testing.T) {
	for _, kind := range []string{"memory", "sqlite"} {
		t.Run(kind, func(t *testing.T) {
			var devices store.Devices
			var security server.SecurityStore
			var contexts store.OSCORECredentials
			if kind == "memory" {
				d := &memory.Devices{}
				devices, security, contexts = d, d.Security(), d.OSCORECredentials()
			} else {
				d, err := sqlite.Open(filepath.Join(t.TempDir(), "devices.db"))
				if err != nil {
					t.Fatal(err)
				}
				defer d.Close()
				devices, security, contexts = d, d.Security(), sqlite.OSCORECredentials(d)
			}
			if _, err := devices.Create("default", store.Device{Endpoint: "pump"}); err != nil {
				t.Fatal(err)
			}
			if err := security.Put(server.SecurityInfo{Endpoint: "other", PSKIdentity: "duplicate", PSKKey: []byte("0123456789abcdef")}); err != nil {
				t.Fatal(err)
			}
			s := server.New(server.Config{Security: security})
			defer s.Close()
			hash := sha256.Sum256([]byte("lwm_test_secret"))
			keys, err := apiv1.LoadKeys(strings.NewReader(fmt.Sprintf("key_test sha256:%x admin\n", hash)))
			if err != nil {
				t.Fatal(err)
			}
			h := apiv1.New(apiv1.Options{Keys: keys, Devices: devices, Server: s, OSCORECredentials: contexts})
			body := `{"psk":{"identity":"duplicate","key":"hex:000102030405060708090a0b0c0d0e0f"},"oscore":{"masterSecret":"hex:aabbccddeeff0011","senderId":"hex:01","recipientId":"hex:02"}}`
			req := httptest.NewRequest(http.MethodPut, "/v1/devices/pump/credentials", strings.NewReader(body))
			req.Header.Set("Authorization", "Bearer lwm_test_secret")
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"duplicate_psk_identity"`) {
				t.Errorf("expected duplicate PSK conflict, got %d %s", w.Code, w.Body)
			}
			if _, ok := security.ByEndpoint("pump"); ok {
				t.Error("PSK was written despite conflict")
			}
			if _, ok := contexts.Get("default", "pump"); ok {
				t.Error("OSCORE was written despite PSK conflict")
			}
			if existing, ok := security.ByEndpoint("other"); !ok || existing.PSKIdentity != "duplicate" {
				t.Error("existing PSK was modified")
			}
		})
	}
}

func TestMixedCredentialLifecycle(t *testing.T) {
	for _, kind := range []string{"memory", "sqlite"} {
		t.Run(kind, func(t *testing.T) {
			var devices store.Devices
			var security server.SecurityStore
			var contexts store.OSCORECredentials
			if kind == "memory" {
				d := &memory.Devices{}
				devices, security, contexts = d, d.Security(), d.OSCORECredentials()
			} else {
				d, err := sqlite.Open(filepath.Join(t.TempDir(), "device.db"))
				if err != nil {
					t.Fatal(err)
				}
				defer d.Close()
				devices, security, contexts = d, d.Security(), sqlite.OSCORECredentials(d)
			}
			s := server.New(server.Config{Security: security})
			defer s.Close()
			hash := sha256.Sum256([]byte("lwm_test_secret"))
			keys, err := apiv1.LoadKeys(strings.NewReader(fmt.Sprintf("key_test sha256:%x admin\n", hash)))
			if err != nil {
				t.Fatal(err)
			}
			h := apiv1.New(apiv1.Options{Keys: keys, Devices: devices, Server: s, OSCORECredentials: contexts})
			call := func(method, path, body string) *httptest.ResponseRecorder {
				req := httptest.NewRequest(method, path, strings.NewReader(body))
				req.Header.Set("Authorization", "Bearer lwm_test_secret")
				w := httptest.NewRecorder()
				h.ServeHTTP(w, req)
				return w
			}
			if w := call(http.MethodPost, "/v1/devices", `{"endpoint":"pump"}`); w.Code != 201 {
				t.Fatalf("create: %d %s", w.Code, w.Body)
			}
			body := `{"psk":{"identity":"pump-id","key":"hex:000102030405060708090a0b0c0d0e0f"},"oscore":{"masterSecret":"hex:aabbccddeeff0011","senderId":"hex:01","recipientId":"hex:02"}}`
			if w := call(http.MethodPut, "/v1/devices/pump/credentials", body); w.Code != 201 {
				t.Fatalf("put: %d %s", w.Code, w.Body)
			}
			if w := call(http.MethodGet, "/v1/devices/pump/credentials", ""); w.Code != 200 || !strings.Contains(w.Body.String(), `"identity":"pump-id"`) || !strings.Contains(w.Body.String(), `"senderId":"hex:01"`) || !strings.Contains(w.Body.String(), `"recipientId":"hex:02"`) || strings.Contains(w.Body.String(), `"key"`) || strings.Contains(w.Body.String(), `masterSecret`) {
				t.Fatalf("get: %d %s", w.Code, w.Body)
			}
			if w := call(http.MethodDelete, "/v1/devices/pump", ""); w.Code != http.StatusNoContent {
				t.Fatalf("delete: %d %s", w.Code, w.Body)
			}
			if _, ok := security.ByEndpoint("pump"); ok {
				t.Error("PSK remains after device deletion")
			}
			if _, ok := contexts.Get("default", "pump"); ok {
				t.Error("OSCORE remains after device deletion")
			}
		})
	}
}
