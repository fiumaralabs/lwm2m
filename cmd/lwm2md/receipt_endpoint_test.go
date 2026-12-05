package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/admission"
	"github.com/fiumaralabs/lwm2m/apiv1"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
)

func TestReceiptEndpointAfterDeviceDeletion(t *testing.T) {
	policy := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req admission.Request
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		now := time.Now()
		body, _ := json.Marshal(map[string]any{"tenant_id": req.TenantID, "identity_id": req.IdentityID, "exchange_id": req.ExchangeID, "request_fingerprint": req.RequestFingerprint, "decision": "allow", "decision_id": "decision", "issued_at": now.Add(-time.Second), "expires_at": now.Add(time.Minute)})
		id, ts := r.Header.Get("webhook-id"), r.Header.Get("webhook-timestamp")
		h := hmac.New(sha256.New, []byte("response-key"))
		fmt.Fprintf(h, "%s.%s.%s", id, ts, body)
		w.Header().Set("webhook-id", id)
		w.Header().Set("webhook-timestamp", ts)
		w.Header().Set("webhook-signature", "v1,"+base64.StdEncoding.EncodeToString(h.Sum(nil)))
		_, _ = w.Write(body)
	}))
	defer policy.Close()
	path := filepath.Join(t.TempDir(), "db")
	bindings, err := admission.OpenSQLiteBindingStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer bindings.Close()
	devices, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer devices.Close()
	keys, err := apiv1.LoadKeys(strings.NewReader(fmt.Sprintf("key_test sha256:%x devices:read,devices:write", sha256.Sum256([]byte("lwm_test_secret")))))
	if err != nil {
		t.Fatal(err)
	}
	handler := apiv1.New(apiv1.Options{Keys: keys, Devices: devices, UplinkReceipts: bindings})
	request := func(method, path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer lwm_test_secret")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	if w := request("POST", "/v1/devices", `{"endpoint":"device-one"}`); w.Code != 201 {
		t.Fatalf("create device: %d %s", w.Code, w.Body.String())
	}
	if _, err := devices.Get("default", "device-one"); err != nil {
		t.Fatalf("device missing from SQLite: %v", err)
	}
	client := admission.NewClient(admission.Config{Enabled: true, Endpoint: policy.URL + "/v1/admission-decisions", Timeout: time.Second, RequestSecrets: []string{"whsec_cmVxdWVzdC1rZXk="}, ResponseSecrets: []string{"whsec_cmVzcG9uc2Uta2V5"}, Transport: policy.Client().Transport, BindingStore: bindings})
	st := newAdmittingRegistrations(devices.Registrations(), &admissionHook{client: client, bindings: bindings})
	identity := server.Identity{Mode: server.ModePSK, PSKIdentity: "synthetic"}
	reg := &server.Registration{ID: "r", Endpoint: "device-one", Identity: identity}
	if _, err := st.AddCheckedContext(server.RegisterContext{Endpoint: reg.Endpoint, Identity: identity, Fingerprint: sha256.Sum256([]byte("request"))}, reg); err != nil {
		t.Fatal(err)
	}
	if registered, ok := devices.Registrations().ByID("r"); !ok || registered.Endpoint != "device-one" {
		t.Fatalf("registration missing from SQLite: %+v", registered)
	}
	mid := uint16(3)
	if fresh, err := st.RecordUplink(reg, receiptPeer{id: identity}, &server.Message{MessageID: &mid}, "send", time.Now()); err != nil || !fresh {
		t.Fatalf("uplink: %v %v", fresh, err)
	}
	if _, ok := st.Remove("r"); !ok {
		t.Fatal("registration not removed")
	}
	if w := request("DELETE", "/v1/devices/device-one", ""); w.Code != 204 {
		t.Fatalf("delete device: %d %s", w.Code, w.Body.String())
	}
	if _, err := devices.Get("default", "device-one"); !errors.Is(err, store.ErrDeviceNotFound) {
		t.Fatalf("device remains in SQLite after deletion: %v", err)
	}
	w := request("GET", "/v1/uplink-receipts", "")
	var page struct {
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil || w.Code != 200 || len(page.Items) != 1 {
		t.Fatalf("response %d %s: %v", w.Code, w.Body.String(), err)
	}
	if page.Items[0]["endpoint"] != "device-one" {
		t.Fatalf("endpoint after deletion: %s", w.Body.String())
	}
}
