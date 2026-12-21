package apiv1

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
)

func TestRequestIDAndAccessLog(t *testing.T) {
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	defer slog.SetDefault(old)
	token := "lwm_test_secret"
	keys, err := LoadKeys(strings.NewReader(fmt.Sprintf("key_test sha256:%x devices:read", sha256.Sum256([]byte(token)))))
	if err != nil {
		t.Fatal(err)
	}
	handler := New(Options{Keys: keys})
	ids := make([]string, 0, 4)
	for _, supplied := range []string{"client.A_1-2", "bad id", strings.Repeat("a", 129), ""} {
		req := httptest.NewRequest("GET", "/v1/devices?private=query-secret", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("X-Request-Id", supplied)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		got := rec.Header().Get("X-Request-Id")
		if !regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`).MatchString(got) {
			t.Errorf("invalid generated id %q", got)
		}
		if supplied == "client.A_1-2" && got != supplied {
			t.Errorf("id %q, want %q", got, supplied)
		}
		if supplied != "client.A_1-2" && (got == supplied || got == "") {
			t.Errorf("id not replaced: %q", got)
		}
		ids = append(ids, got)
		line := logs.String()
		if !strings.Contains(line, got) || !strings.Contains(line, `"status":200`) || !strings.Contains(line, `"tenant_id":"default"`) {
			t.Errorf("missing log fields: %s", line)
		}
		if strings.Contains(line, token) || strings.Contains(line, "query-secret") {
			t.Errorf("secret logged: %s", line)
		}
		logs.Reset()
	}
	if ids[1] == ids[2] || ids[1] == ids[3] || ids[2] == ids[3] {
		t.Errorf("repeated ids: %v", ids)
	}
}

func TestAccessLogUsesOpenAPIRoutePattern(t *testing.T) {
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	defer slog.SetDefault(old)
	mux := http.NewServeMux()
	mux.Handle("/v1/", New(Options{}))
	mux.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/v1/devices/my-device", nil))
	if !strings.Contains(logs.String(), `"route":"/v1/devices/{ep}"`) {
		t.Fatalf("expected route pattern, got %s", logs.String())
	}
}

func TestAccessLogInformationalResponse(t *testing.T) {
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	defer slog.SetDefault(old)
	h := accessLog(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusEarlyHints)
		w.WriteHeader(http.StatusNoContent)
	}))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/v1/test", nil))
	if !strings.Contains(logs.String(), `"status":204`) {
		t.Fatalf("wrong final status: %s", logs.String())
	}
}
