package apiv1

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAuditRequestID(t *testing.T) {
	h := keyHandler(t)
	for _, supplied := range []string{"abc-123", "", "bad id"} {
		r := httptest.NewRequest("POST", "/v1/devices", strings.NewReader(`{"endpoint":"device-`+strings.ReplaceAll(supplied, " ", "-")+`"}`))
		r.Header.Set("Authorization", "Bearer lwm_root_synthetic")
		if supplied != "" {
			r.Header.Set("X-Request-Id", supplied)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != 201 {
			t.Fatalf("mutation: %d %s", w.Code, w.Body)
		}
		id := w.Header().Get("X-Request-Id")
		if id == "" || (supplied == "abc-123" && id != supplied) || (supplied == "bad id" && id == supplied) {
			t.Fatalf("response id %q", id)
		}
		log := keyRequest(h, "GET", "/v1/audit-log", "lwm_root_synthetic", "")
		var page struct {
			Items []struct {
				RequestID string `json:"requestId"`
			} `json:"items"`
		}
		if err := json.Unmarshal(log.Body.Bytes(), &page); err != nil {
			t.Fatal(err)
		}
		if len(page.Items) == 0 || page.Items[0].RequestID != id {
			t.Fatalf("audit id differs from response %q: %s", id, log.Body)
		}
	}
}
