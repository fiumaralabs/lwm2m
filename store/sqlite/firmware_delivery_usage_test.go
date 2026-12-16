package sqlite_test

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

func TestFirmwareDeliveryUsageTenantRecreation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "usage.db")
	db, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if !db.Tenants().Create(apiv1.Tenant{ID: "a"}) {
		t.Fatal("create")
	}
	db.Firmware().AddFirmwareDelivery("a", "2026-01-01", 10)
	db.Firmware().AddFirmwareDelivery("b", "2026-01-01", 7)
	if !db.Tenants().Delete("a") {
		t.Fatal("delete")
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if !db.Tenants().Create(apiv1.Tenant{ID: "a"}) {
		t.Fatal("recreate")
	}
	if got := db.Firmware().FirmwareDelivery("a")["2026-01-01"]; got != 0 {
		t.Fatalf("recreated tenant got %d", got)
	}
	if got := db.Firmware().FirmwareDelivery("b")["2026-01-01"]; got != 7 {
		t.Fatalf("other tenant got %d", got)
	}
}

func TestFirmwareDeliveryUsageSurvivesRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "usage.db")
	platform, admin := "lwm_platform_test", "lwm_admin_test"
	keys, err := apiv1.LoadKeys(strings.NewReader(fmt.Sprintf("key_platform sha256:%x platform\nkey_admin sha256:%x admin\n", sha256.Sum256([]byte(platform)), sha256.Sum256([]byte(admin)))))
	if err != nil {
		t.Fatal(err)
	}
	db, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	fw := db.Firmware()
	if err := fw.Create("default", apiv1.Firmware{ID: "fw", Status: "empty"}); err != nil {
		t.Fatal(err)
	}
	fw.PutFirmwareContent("default", "fw", []byte("hello"))
	h := apiv1.New(apiv1.Options{Keys: keys, Firmware: fw})
	request := func(method, path, token, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+token)
		if body != "" {
			r.Header.Set("Content-Type", "application/json")
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body)
		}
		return w
	}
	for i := 0; i < 2; i++ {
		request("GET", "/v1/firmware/fw/content", admin, "", 200)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	h = apiv1.New(apiv1.Options{Keys: keys, Firmware: db.Firmware()})
	request("POST", "/v1/tenants", platform, `{"id":"other","name":"Other"}`, 201)
	for _, tc := range []struct {
		tenant string
		want   int64
	}{{"default", 10}, {"other", 0}} {
		w := request("GET", "/v1/tenants/"+tc.tenant+"/usage", platform, "", 200)
		var result struct {
			Daily map[string]struct {
				Bytes int64 `json:"firmwareBytesDelivered"`
			} `json:"daily"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		if got := result.Daily[time.Now().UTC().Format(time.DateOnly)].Bytes; got != tc.want {
			t.Errorf("tenant %s: got %d want %d", tc.tenant, got, tc.want)
		}
	}
}
