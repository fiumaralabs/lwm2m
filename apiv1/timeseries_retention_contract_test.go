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
	"github.com/fiumaralabs/lwm2m/store/sqlite"
)

func TestTenantTimeSeriesRetention(t *testing.T) {
	for _, backend := range []string{"memory", "sqlite"} {
		for _, tc := range []struct{ tenant, profile, want int }{{0, 90, 2}, {1, 90, 1}, {90, 1, 1}, {0, 0, 2}} {
			t.Run(fmt.Sprintf("%s/tenant-%d-profile-%d", backend, tc.tenant, tc.profile), func(t *testing.T) {
				var series apiv1.TimeSeriesStore = apiv1.NewMemoryTimeSeriesStore()
				if backend == "sqlite" {
					db, err := sqlite.Open(filepath.Join(t.TempDir(), "series.db"))
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() { _ = db.Close() })
					series = db.TimeSeries()
				}
				profiles := apiv1.NewMemoryDeviceProfileStore()
				if err := profiles.Create("default", apiv1.DeviceProfile{ID: "p", Name: "p", Timeseries: json.RawMessage(fmt.Sprintf(`{"retentionDays":%d}`, tc.profile))}); err != nil {
					t.Fatal(err)
				}
				key := "lwm_test_retention"
				hash := sha256.Sum256([]byte(key))
				keys, err := apiv1.LoadKeys(strings.NewReader(fmt.Sprintf("key_test sha256:%x platform,devices:read,devices:write", hash)))
				if err != nil {
					t.Fatal(err)
				}
				h := apiv1.New(apiv1.Options{Keys: keys, TimeSeries: series, DeviceProfiles: profiles})
				req := func(method, path, body string) *httptest.ResponseRecorder {
					r := httptest.NewRequest(method, path, strings.NewReader(body))
					r.Header.Set("Authorization", "Bearer "+key)
					r.Header.Set("Content-Type", "application/json")
					w := httptest.NewRecorder()
					h.ServeHTTP(w, r)
					return w
				}
				if w := req("PATCH", "/v1/tenants/default", fmt.Sprintf(`{"limits":{"timeseriesRetentionDays":%d}}`, tc.tenant)); w.Code != 200 {
					t.Fatalf("tenant: %d %s", w.Code, w.Body)
				}
				if w := req("POST", "/v1/devices", `{"endpoint":"pump","profile":"p"}`); w.Code != 201 {
					t.Fatalf("device: %d %s", w.Code, w.Body)
				}
				now := time.Now().UTC().Truncate(time.Second)
				for _, pair := range [][2]string{{"other", "pump"}, {"default", "other"}} {
					if err := series.Append(pair[0], pair[1], "/3/0/1", now.Add(-48*time.Hour), 9); err != nil {
						t.Fatal(err)
					}
				}
				for _, p := range []struct {
					at time.Time
					v  int
				}{{now.Add(-48 * time.Hour), 1}, {now, 2}} {
					if err := series.Append("default", "pump", "/3/0/1", p.at, p.v); err != nil {
						t.Fatal(err)
					}
				}
				path := fmt.Sprintf("/v1/devices/pump/timeseries?path=/3/0/1&from=%s&to=%s", now.Add(-72*time.Hour).Format(time.RFC3339), now.Add(time.Hour).Format(time.RFC3339))
				w := req("GET", path, "")
				var result struct {
					Series []struct {
						Points []apiv1.TimeSeriesPoint `json:"points"`
					} `json:"series"`
				}
				if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || w.Code != 200 || len(result.Series) != 1 {
					t.Fatalf("read: %d %s (%v)", w.Code, w.Body, err)
				}
				want := tc.want
				if len(result.Series[0].Points) != want {
					t.Errorf("returned %d points, want %d", len(result.Series[0].Points), want)
				}
				points, err := series.Query("default", "pump", "/3/0/1", now.Add(-72*time.Hour), now.Add(time.Hour))
				if err != nil || len(points) != want {
					t.Errorf("stored %d points, want %d: %v", len(points), want, err)
				}
				for _, pair := range [][2]string{{"other", "pump"}, {"default", "other"}} {
					points, err := series.Query(pair[0], pair[1], "/3/0/1", now.Add(-72*time.Hour), now.Add(time.Hour))
					if err != nil || len(points) != 1 {
						t.Errorf("unrelated series %v: %v %v", pair, points, err)
					}
				}
			})
		}
	}
}
