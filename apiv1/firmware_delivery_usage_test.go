package apiv1

import (
	"crypto/sha256"
	"encoding/json"
	"testing"
	"time"
)

func TestFirmwareDeliveryUsage(t *testing.T) {
	keys := Keys{entries: map[string]credential{
		"a":        {hash: sha256.Sum256([]byte("lwm_a_secret")), scopes: ",devices:read,", tenant: "a"},
		"platform": {hash: sha256.Sum256([]byte("lwm_platform_test")), scopes: ",platform,", tenant: "default"},
	}}
	firmware := NewMemoryFirmwareStore()
	if err := firmware.Create("a", Firmware{ID: "fw", Status: "empty"}); err != nil {
		t.Fatal(err)
	}
	firmware.(FirmwareContentStore).PutFirmwareContent("a", "fw", []byte("hello"))
	h := New(Options{Keys: keys, Firmware: firmware})
	for _, tenant := range []string{"a", "b"} {
		w := keyRequest(h, "POST", "/v1/tenants", "lwm_platform_test", `{"id":"`+tenant+`","name":"test"}`)
		if w.Code != 201 {
			t.Fatalf("tenant: %d %s", w.Code, w.Body)
		}
	}
	for i := 0; i < 2; i++ {
		w := keyRequest(h, "GET", "/v1/firmware/fw/content", "lwm_a_secret", "")
		if w.Code != 200 || w.Body.String() != "hello" {
			t.Fatalf("download: %d %s", w.Code, w.Body)
		}
	}
	for _, tc := range []struct {
		tenant string
		want   int64
	}{{"a", 10}, {"b", 0}} {
		w := keyRequest(h, "GET", "/v1/tenants/"+tc.tenant+"/usage", "lwm_platform_test", "")
		var usage struct {
			Daily map[string]struct {
				Bytes int64 `json:"firmwareBytesDelivered"`
			} `json:"daily"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &usage); err != nil {
			t.Fatal(err)
		}
		if got := usage.Daily[time.Now().UTC().Format(time.DateOnly)].Bytes; w.Code != 200 || got != tc.want {
			t.Errorf("tenant %s: got %d want %d, status %d, %s", tc.tenant, got, tc.want, w.Code, w.Body)
		}
	}
	if w := keyRequest(h, "DELETE", "/v1/tenants/a", "lwm_platform_test", ""); w.Code != 204 {
		t.Fatalf("delete: %d %s", w.Code, w.Body)
	}
	if w := keyRequest(h, "POST", "/v1/tenants", "lwm_platform_test", `{"id":"a","name":"new"}`); w.Code != 201 {
		t.Fatalf("recreate: %d %s", w.Code, w.Body)
	}
	w := keyRequest(h, "GET", "/v1/tenants/a/usage", "lwm_platform_test", "")
	var usage struct {
		Daily map[string]struct {
			Bytes int64 `json:"firmwareBytesDelivered"`
		} `json:"daily"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &usage); err != nil {
		t.Fatal(err)
	}
	if got := usage.Daily[time.Now().UTC().Format(time.DateOnly)].Bytes; w.Code != 200 || got != 0 {
		t.Fatalf("recreated tenant: got %d want 0, status %d", got, w.Code)
	}
}
