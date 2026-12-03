package apiv1

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/admission"
)

func TestUplinkReceiptPagesAndTenantIsolation(t *testing.T) {
	ctx := context.Background()
	s, err := admission.OpenSQLiteBindingStore(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, tenant := range []string{"default", "other"} {
		if err := s.GrandfatherIdentities(ctx, tenant, []string{"id"}); err != nil {
			t.Fatal(err)
		}
	}
	for _, item := range []struct{ tenant, op string }{{"default", "send"}, {"other", "notify"}, {"default", "notify"}, {"default", "send"}} {
		if _, err := s.RecordCompletedUplink(ctx, item.tenant, "id", "", item.op, time.Unix(1700000000, 0)); err != nil {
			t.Fatal(err)
		}
	}
	keys := deviceKeys()
	keys.entries["other"] = credential{hash: sha256.Sum256([]byte("lwm_other_secret")), scopes: ",devices:read,", tenant: "other"}
	h := New(Options{Keys: keys, UplinkReceipts: s})
	request := func(path, token string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", path, nil)
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	var info struct {
		Capabilities map[string]bool `json:"capabilities"`
	}
	w := request("/v1/info", "lwm_test_secret")
	if json.Unmarshal(w.Body.Bytes(), &info) != nil || !info.Capabilities["uplink_receipts"] {
		t.Fatalf("info: %s", w.Body.String())
	}
	var page struct {
		Items []admission.UplinkReceipt `json:"items"`
		Next  string                    `json:"nextCursor"`
	}
	w = request("/v1/uplink-receipts?limit=2", "lwm_test_secret")
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &page) != nil || len(page.Items) != 2 || page.Items[0].Operation != "send" || page.Items[1].Operation != "notify" || page.Next == "" {
		t.Fatalf("page: %d %s", w.Code, w.Body.String())
	}
	first := page.Next
	w = request("/v1/uplink-receipts?limit=2&cursor="+first, "lwm_test_secret")
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &page) != nil || len(page.Items) != 1 || page.Items[0].Operation != "send" || page.Next == first {
		t.Fatalf("second page: %d %s", w.Code, w.Body.String())
	}
	w = request("/v1/uplink-receipts?cursor="+first, "lwm_other_secret")
	if w.Code != 400 {
		t.Fatalf("cross-tenant cursor: %d %s", w.Code, w.Body.String())
	}
	w = request("/v1/uplink-receipts", "lwm_other_secret")
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &page) != nil || len(page.Items) != 1 || page.Items[0].Operation != "notify" {
		t.Fatalf("other tenant: %d %s", w.Code, w.Body.String())
	}
	for _, query := range []string{"limit=0", "limit=501", "cursor=bogus", "limit=1&limit=2", "unknown=x"} {
		w = request("/v1/uplink-receipts?"+query, "lwm_test_secret")
		if w.Code != 400 {
			t.Fatalf("%s: %d %s", query, w.Code, w.Body.String())
		}
	}
}
