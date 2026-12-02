package apiv1

import (
	"encoding/json"
	"net/http/httptest"
	"testing"
)

func TestUplinkReceiptsDisabledContract(t *testing.T) {
	h := New(Options{Keys: deviceKeys()})
	w := deviceRequest(h, "GET", "/v1/uplink-receipts", "")
	if w.Code != 404 || w.Header().Get("Content-Type") != "application/problem+json" {
		t.Fatalf("disabled response: %d %q", w.Code, w.Header().Get("Content-Type"))
	}
	var p map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &p); err != nil || p["code"] != "not_found" {
		t.Fatalf("problem %s %v", w.Body.String(), err)
	}
	info := deviceRequest(h, "GET", "/v1/info", "")
	var got struct {
		Capabilities map[string]bool `json:"capabilities"`
	}
	if err := json.Unmarshal(info.Body.Bytes(), &got); err != nil || got.Capabilities["uplink_receipts"] {
		t.Fatalf("info: %s %v", info.Body.String(), err)
	}
	unauth := httptest.NewRecorder()
	h.ServeHTTP(unauth, httptest.NewRequest("GET", "/v1/uplink-receipts", nil))
	if unauth.Code != 401 {
		t.Fatalf("unauthenticated status %d", unauth.Code)
	}
}
