package apiv1_test

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/apiv1"
	"github.com/fiumaralabs/lwm2m/store"
	"github.com/fiumaralabs/lwm2m/store/memory"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
)

func TestTenantUsageDailyActiveDevices(t *testing.T) {
	for _, backend := range []string{"memory", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			now := time.Date(2026, 1, 1, 23, 0, 0, 0, time.UTC)
			var events store.Events
			if backend == "memory" {
				events = &memory.Events{Clock: func() time.Time { return now }}
			} else {
				db, err := sqlite.Open(filepath.Join(t.TempDir(), "events.db"))
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = db.Close() })
				e := db.Events()
				e.Clock = func() time.Time { return now }
				events = e
			}
			hash := sha256.Sum256([]byte("lwm_platform_synthetic"))
			keys, err := apiv1.LoadKeys(strings.NewReader(fmt.Sprintf("key_platform sha256:%x platform", hash)))
			if err != nil {
				t.Fatal(err)
			}
			h := apiv1.New(apiv1.Options{Keys: keys, EventOptions: apiv1.EventOptions{Events: events}})
			request := func(method, path, body string) *httptest.ResponseRecorder {
				r := httptest.NewRequest(method, path, strings.NewReader(body))
				r.Header.Set("Authorization", "Bearer lwm_platform_synthetic")
				w := httptest.NewRecorder()
				h.ServeHTTP(w, r)
				return w
			}
			for _, id := range []string{"a", "b"} {
				w := request("POST", "/v1/tenants", fmt.Sprintf(`{"id":%q,"name":%q}`, id, id))
				if w.Code != 201 {
					t.Fatalf("tenant: %d %s", w.Code, w.Body)
				}
			}
			for _, e := range []struct{ tenant, kind, device string }{
				{"a", "lwm2m.registration.created", "one"}, {"a", "lwm2m.registration.updated", "one"},
				{"a", "lwm2m.notification", "two"}, {"b", "lwm2m.send", "one"},
				{"a", "lwm2m.device.created", "ignored"}, {"a", "lwm2m.registration.deleted", "ignored"},
			} {
				if _, err := events.Append(e.tenant, e.kind, e.device, nil); err != nil {
					t.Fatal(err)
				}
			}
			now = now.Add(2 * time.Hour)
			if _, err := events.Append("a", "lwm2m.device.created", "ignored", nil); err != nil {
				t.Fatal(err)
			}
			for _, tc := range []struct {
				tenant, date string
				want         int
			}{{"a", "2026-01-01", 2}, {"b", "2026-01-01", 1}, {"a", "2026-01-02", 0}} {
				w := request("GET", "/v1/tenants/"+tc.tenant+"/usage", "")
				var v struct {
					Daily map[string]struct {
						Active *int `json:"activeDevices"`
					} `json:"daily"`
				}
				if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
					t.Fatal(err)
				}
				got := v.Daily[tc.date].Active
				if w.Code != 200 || got == nil || *got != tc.want {
					t.Errorf("%s %s: got %d %s, want activeDevices %d", tc.tenant, tc.date, w.Code, w.Body, tc.want)
				}
			}
		})
	}
}
