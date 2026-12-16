package apiv1

import (
	"crypto/sha256"
	"encoding/json"
	"net/http/httptest"
	"reflect"
	"testing"
)

func TestFirmwarePullURIs(t *testing.T) {
	keys := Keys{entries: map[string]credential{"a": {hash: sha256.Sum256([]byte("lwm_a_secret")), scopes: ",devices:read,", tenant: "a"}}}
	store := NewMemoryFirmwareStore()
	for _, f := range []Firmware{{ID: "fw_ready", Status: "ready"}, {ID: "fw_empty", Status: "empty"}} {
		if err := store.Create("a", f); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name        string
		bases, want map[string]string
	}{
		{"listeners", map[string]string{"coap": "coap://public.example:5693", "coaps": "coaps://public.example:5694"}, map[string]string{"coap": "coap://public.example:5693/fw/fw_ready", "coaps": "coaps://public.example:5694/fw/fw_ready"}},
		{"no listener", nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := New(Options{Keys: keys, Firmware: store, FirmwareBaseURIs: tc.bases})
			get := func(path string) map[string]any {
				t.Helper()
				r := httptest.NewRequest("GET", path, nil)
				r.Host = "attacker.example"
				r.Header.Set("Authorization", "Bearer lwm_a_secret")
				w := httptest.NewRecorder()
				h.ServeHTTP(w, r)
				if w.Code != 200 {
					t.Fatalf("%s: %d %s", path, w.Code, w.Body.String())
				}
				var v map[string]any
				if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
					t.Fatal(err)
				}
				return v
			}
			check := func(v map[string]any, ready bool) {
				t.Helper()
				var got map[string]string
				if raw, ok := v["uris"]; ok {
					got = map[string]string{}
					for k, val := range raw.(map[string]any) {
						got[k] = val.(string)
					}
				}
				want := tc.want
				if !ready {
					want = nil
				}
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("%s: got %v want %v", v["id"], got, want)
				}
			}
			check(get("/v1/firmware/fw_ready"), true)
			check(get("/v1/firmware/fw_empty"), false)
			items := get("/v1/firmware")["items"].([]any)
			if len(items) != 2 {
				t.Fatal(items)
			}
			for _, item := range items {
				v := item.(map[string]any)
				check(v, v["id"] == "fw_ready")
			}
		})
	}
}
