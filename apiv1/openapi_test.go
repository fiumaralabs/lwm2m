package apiv1

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestOpenAPIUnauthenticated(t *testing.T) {
	keys, err := LoadKeys(strings.NewReader(fmt.Sprintf("key_test sha256:%x admin", sha256.Sum256([]byte("lwm_test_secret")))))
	if err != nil {
		t.Fatal(err)
	}
	h := New(Options{Keys: keys})
	secured := httptest.NewRecorder()
	h.ServeHTTP(secured, httptest.NewRequest(http.MethodGet, "/v1/info", nil))
	if secured.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated control: status %d, want 401", secured.Code)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/openapi.json", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("GET /v1/openapi.json: status %d, want 200", w.Code)
	}
	if got := w.Header().Get("Content-Type"); got != "application/json" {
		t.Fatalf("content type %q", got)
	}
	var doc struct {
		OpenAPI string                     `json:"openapi"`
		Paths   map[string]json.RawMessage `json:"paths"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if doc.OpenAPI != "3.1.0" {
		t.Fatalf("OpenAPI version %q", doc.OpenAPI)
	}
	if _, ok := doc.Paths["/v1/openapi.json"]; !ok {
		t.Fatal("OpenAPI endpoint is not documented")
	}
}

func TestOpenAPIModelDocumented(t *testing.T) {
	var doc struct {
		Paths map[string]map[string]json.RawMessage `json:"paths"`
	}
	if err := json.Unmarshal(openAPIDocument, &doc); err != nil {
		t.Fatal(err)
	}
	if _, ok := doc.Paths["/v1/models/{id}"]["get"]; !ok {
		t.Fatal("model GET is not documented")
	}
}

func TestOpenAPIMethodNotAllowed(t *testing.T) {
	w := httptest.NewRecorder()
	New(Options{}).ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/openapi.json", nil))
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST: status %d, want 405", w.Code)
	}
	if got := w.Header().Get("Allow"); got != "GET" {
		t.Fatalf("Allow: %q, want GET", got)
	}
}

// Probes are an explicit sample of implemented method and path pairs.
var openAPIRoutes = []struct {
	Method, Path, Example string
	Status                int
}{
	{"GET", "/v1/openapi.json", "/v1/openapi.json", 200},
	{"GET", "/v1/info", "/v1/info", 200},
	{"GET", "/v1/uplink-receipts", "/v1/uplink-receipts", 404},
	{"GET", "/v1/uplink-receipt-coverage", "/v1/uplink-receipt-coverage", 404},
	{"GET", "/v1/uplink-receipt-gaps", "/v1/uplink-receipt-gaps", 404},
	{"GET", "/v1/events", "/v1/events", 200},
	{"GET", "/v1/devices", "/v1/devices", 200},
	{"POST", "/v1/devices", "/v1/devices", 400},
	{"GET", "/v1/device-creates/{id}", "/v1/device-creates/probe", 200},
	{"PUT", "/v1/device-creates/{id}", "/v1/device-creates/probe", 400},
	{"DELETE", "/v1/device-creates/{id}", "/v1/device-creates/probe", 404},
	{"GET", "/v1/device-profiles", "/v1/device-profiles", 200},
	{"POST", "/v1/device-profiles", "/v1/device-profiles", 400},
	{"GET", "/v1/jobs", "/v1/jobs", 200},
	{"POST", "/v1/jobs", "/v1/jobs", 400},
	{"GET", "/v1/firmware", "/v1/firmware", 200},
	{"POST", "/v1/firmware", "/v1/firmware", 400},
	{"GET", "/v1/trust-anchors", "/v1/trust-anchors", 200},
	{"POST", "/v1/trust-anchors", "/v1/trust-anchors", 400},
	{"GET", "/v1/est", "/v1/est", 200},
	{"PUT", "/v1/est", "/v1/est", 400},
	{"GET", "/v1/models", "/v1/models", 200},
	{"GET", "/v1/models/{id}", "/v1/models/3", 200},
	{"POST", "/v1/models", "/v1/models", 415},
	{"GET", "/v1/webhooks", "/v1/webhooks", 200},
	{"POST", "/v1/webhooks", "/v1/webhooks", 400},
	{"GET", "/v1/api-keys", "/v1/api-keys", 200},
	{"POST", "/v1/api-keys", "/v1/api-keys", 400},
	{"GET", "/v1/settings", "/v1/settings", 200},
	{"PATCH", "/v1/settings", "/v1/settings", 415},
	{"GET", "/v1/audit-log", "/v1/audit-log", 200},
	{"GET", "/v1/operations", "/v1/operations", 200},
	{"GET", "/v1/devices/{ep}", "/v1/devices/probe", 200},
	{"PATCH", "/v1/devices/{ep}", "/v1/devices/probe", 400},
	{"DELETE", "/v1/devices/{ep}", "/v1/devices/probe", 204},
	{"GET", "/v1/devices/{ep}/state", "/v1/devices/probe/state", 200},
	{"GET", "/v1/devices/{ep}/registration", "/v1/devices/probe/registration", 404},
	{"DELETE", "/v1/devices/{ep}/registration", "/v1/devices/probe/registration", 404},
	{"GET", "/v1/devices/{ep}/model", "/v1/devices/probe/model", 404},
	{"GET", "/v1/devices/{ep}/events", "/v1/devices/probe/events", 200},
	{"GET", "/v1/devices/{ep}/credentials", "/v1/devices/probe/credentials", 404},
	{"PUT", "/v1/devices/{ep}/credentials", "/v1/devices/probe/credentials", 404},
	{"DELETE", "/v1/devices/{ep}/credentials", "/v1/devices/probe/credentials", 404},
	{"GET", "/v1/devices/{ep}/bootstrap", "/v1/devices/probe/bootstrap", 404},
	{"PUT", "/v1/devices/{ep}/bootstrap", "/v1/devices/probe/bootstrap", 400},
	{"DELETE", "/v1/devices/{ep}/bootstrap", "/v1/devices/probe/bootstrap", 404},
	{"GET", "/v1/devices/{ep}/bootstrap/credentials", "/v1/devices/probe/bootstrap/credentials", 404},
	{"PUT", "/v1/devices/{ep}/bootstrap/credentials", "/v1/devices/probe/bootstrap/credentials", 400},
	{"DELETE", "/v1/devices/{ep}/bootstrap/credentials", "/v1/devices/probe/bootstrap/credentials", 404},
	{"GET", "/v1/devices/{ep}/bootstrap/sessions", "/v1/devices/probe/bootstrap/sessions", 200},
	{"GET", "/v1/devices/{ep}/operations", "/v1/devices/probe/operations", 200},
	{"POST", "/v1/devices/{ep}/operations", "/v1/devices/probe/operations", 503},
	{"GET", "/v1/devices/{ep}/observations", "/v1/devices/probe/observations", 200},
	{"POST", "/v1/devices/{ep}/observations", "/v1/devices/probe/observations", 400},
	{"GET", "/v1/devices/{ep}/timeseries", "/v1/devices/probe/timeseries", 400},
	{"GET", "/v1/devices/{ep}/firmware-updates", "/v1/devices/probe/firmware-updates", 200},
	{"POST", "/v1/devices/{ep}/firmware-updates", "/v1/devices/probe/firmware-updates", 400},
	{"GET", "/v1/observations/{id}", "/v1/observations/probe", 200},
	{"PATCH", "/v1/observations/{id}", "/v1/observations/probe", 400},
	{"DELETE", "/v1/observations/{id}", "/v1/observations/probe", 204},
	{"GET", "/v1/operations/{id}", "/v1/operations/probe", 200},
	{"DELETE", "/v1/operations/{id}", "/v1/operations/probe", 503},
	{"POST", "/v1/device-profiles/{id}/apply", "/v1/device-profiles/probe/apply", 202},
	{"GET", "/v1/device-profiles/{id}", "/v1/device-profiles/probe", 200},
	{"PATCH", "/v1/device-profiles/{id}", "/v1/device-profiles/probe", 415},
	{"DELETE", "/v1/device-profiles/{id}", "/v1/device-profiles/probe", 204},
	{"GET", "/v1/jobs/{id}", "/v1/jobs/probe", 200},
	{"GET", "/v1/jobs/{id}/tasks", "/v1/jobs/probe/tasks", 200},
	{"POST", "/v1/jobs/{id}/pause", "/v1/jobs/probe/pause", 409},
	{"POST", "/v1/jobs/{id}/resume", "/v1/jobs/probe/resume", 200},
	{"POST", "/v1/jobs/{id}/cancel", "/v1/jobs/probe/cancel", 200},
	{"GET", "/v1/firmware/{id}", "/v1/firmware/probe", 200},
	{"GET", "/v1/firmware/{id}/content", "/v1/firmware/probe/content", 404},
	{"PUT", "/v1/firmware/{id}/content", "/v1/firmware/probe/content", 415},
	{"PATCH", "/v1/firmware/{id}", "/v1/firmware/probe", 400},
	{"DELETE", "/v1/firmware/{id}", "/v1/firmware/probe", 204},
	{"GET", "/v1/firmware-updates/{id}", "/v1/firmware-updates/fwu_probe", 200},
	{"DELETE", "/v1/firmware-updates/{id}", "/v1/firmware-updates/fwu_probe", 204},
	{"GET", "/v1/trust-anchors/{id}", "/v1/trust-anchors/probe", 200},
	{"DELETE", "/v1/trust-anchors/{id}", "/v1/trust-anchors/probe", 204},
	{"GET", "/v1/webhooks/{id}", "/v1/webhooks/probe", 200},
	{"PATCH", "/v1/webhooks/{id}", "/v1/webhooks/probe", 400},
	{"DELETE", "/v1/webhooks/{id}", "/v1/webhooks/probe", 204},
	{"POST", "/v1/webhooks/{id}/rotate-secret", "/v1/webhooks/probe/rotate-secret", 200},
	{"GET", "/v1/webhooks/{id}/deliveries", "/v1/webhooks/probe/deliveries", 200},
	{"POST", "/v1/webhooks/{id}/deliveries/{deliveryId}/retry", "/v1/webhooks/probe/deliveries/probe/retry", 404},
	{"POST", "/v1/webhooks/{id}/test", "/v1/webhooks/probe/test", 200},
	{"DELETE", "/v1/api-keys/{id}", "/v1/api-keys/probe", 204},
	{"DELETE", "/v1/models/{id}/versions/{version}", "/v1/models/50000/versions/1.0", 204},
	{"GET", "/v1/tenants", "/v1/tenants", 200},
	{"POST", "/v1/tenants", "/v1/tenants", 400},
	{"GET", "/v1/tenants/{id}", "/v1/tenants/default", 200},
	{"PATCH", "/v1/tenants/{id}", "/v1/tenants/default", 400},
	{"DELETE", "/v1/tenants/{id}", "/v1/tenants/default", 403},
	{"GET", "/v1/tenants/{id}/usage", "/v1/tenants/default/usage", 200},
	{"GET", "/v1/devices/{ep}/end-devices", "/v1/devices/probe/end-devices", 200},
}
