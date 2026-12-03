package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/admission"
	"github.com/fiumaralabs/lwm2m/apiv1"
	"github.com/fiumaralabs/lwm2m/leshanapi"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
)

func TestDaemonUplinkReceiptCapabilityWiring(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		t.Run(fmt.Sprint(enabled), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "db")
			devices, err := sqlite.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer devices.Close()
			var hook *admissionHook
			if enabled {
				bindings, err := admission.OpenSQLiteBindingStore(path)
				if err != nil {
					t.Fatal(err)
				}
				defer bindings.Close()
				hook = &admissionHook{bindings: bindings}
				if err := bindings.GrandfatherIdentities(context.Background(), "default", []string{"id"}); err != nil {
					t.Fatal(err)
				}
				if _, err := bindings.RecordCompletedUplink(context.Background(), "default", "id", "", "send", time.Now()); err != nil {
					t.Fatal(err)
				}
			}
			keys, err := apiv1.LoadKeys(strings.NewReader(fmt.Sprintf("key_test sha256:%x devices:read", sha256.Sum256([]byte("lwm_test_secret")))))
			if err != nil {
				t.Fatal(err)
			}
			srv, handler, executor, dispatcher := newDaemonWithAdmission(server.Config{}, leshanapi.New(leshanapi.Options{}), keys, true, apiv1.NewMemoryBootstrapSessionStore(), nil, hook, devices)
			defer srv.Close()
			defer executor.Close()
			defer dispatcher.Close()
			get := func(path string) *httptest.ResponseRecorder {
				r := httptest.NewRequest("GET", path, nil)
				r.Header.Set("Authorization", "Bearer lwm_test_secret")
				w := httptest.NewRecorder()
				handler.ServeHTTP(w, r)
				return w
			}
			w := get("/v1/info")
			var info struct {
				Capabilities map[string]bool `json:"capabilities"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &info); err != nil || info.Capabilities["uplink_receipts"] != enabled {
				t.Fatalf("info %s, %v", w.Body.String(), err)
			}
			w = get("/v1/uplink-receipts")
			if enabled && (w.Code != 200 || !strings.Contains(w.Body.String(), `"operation":"send"`)) || !enabled && w.Code != 404 {
				t.Fatalf("receipts %d %s", w.Code, w.Body.String())
			}
		})
	}
}
