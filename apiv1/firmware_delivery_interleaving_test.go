package apiv1

import (
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

type blockedFirmwareWriter struct {
	*httptest.ResponseRecorder
	entered chan struct{}
	release chan struct{}
}

func (w *blockedFirmwareWriter) Write(p []byte) (int, error) {
	close(w.entered)
	<-w.release
	return w.ResponseRecorder.Write(p)
}

func TestFirmwareDeliveryDoesNotBlockTenantLifecycle(t *testing.T) {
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
	if w := keyRequest(h, "POST", "/v1/tenants", "lwm_platform_test", `{"id":"a","name":"old"}`); w.Code != 201 {
		t.Fatal(w.Code, w.Body)
	}
	w := &blockedFirmwareWriter{ResponseRecorder: httptest.NewRecorder(), entered: make(chan struct{}), release: make(chan struct{})}
	req := httptest.NewRequest(http.MethodGet, "/v1/firmware/fw/content", nil)
	req.Header.Set("Authorization", "Bearer lwm_a_secret")
	done := make(chan struct{})
	go func() { defer close(done); h.ServeHTTP(w, req) }()
	<-w.entered
	released := false
	defer func() {
		if !released {
			close(w.release)
			<-done
		}
	}()
	lifecycle := make(chan string, 1)
	go func() {
		for _, op := range []struct {
			method, path, body string
			want               int
		}{
			{"POST", "/v1/tenants", `{"id":"b","name":"other"}`, 201},
			{"DELETE", "/v1/tenants/a", "", 204},
			{"POST", "/v1/tenants", `{"id":"a","name":"new"}`, 201},
		} {
			r := keyRequest(h, op.method, op.path, "lwm_platform_test", op.body)
			if r.Code != op.want {
				lifecycle <- op.method + " " + op.path + ": " + r.Body.String()
				return
			}
		}
		lifecycle <- ""
	}()
	select {
	case err := <-lifecycle:
		if err != "" {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("tenant lifecycle blocked by firmware response")
	}
	current := keyRequest(h, "GET", "/v1/firmware/fw/content", "lwm_a_secret", "")
	if current.Code != 200 {
		t.Fatalf("new tenant download: %d %s", current.Code, current.Body)
	}
	close(w.release)
	<-done
	released = true
	r := keyRequest(h, "GET", "/v1/tenants/a/usage", "lwm_platform_test", "")
	var usage struct {
		Daily map[string]struct {
			Bytes int64 `json:"firmwareBytesDelivered"`
		} `json:"daily"`
	}
	if err := json.Unmarshal(r.Body.Bytes(), &usage); err != nil {
		t.Fatal(err)
	}
	if got := usage.Daily[time.Now().UTC().Format(time.DateOnly)].Bytes; r.Code != 200 || got != 5 {
		t.Fatalf("new tenant usage: status %d, bytes %d", r.Code, got)
	}
}
