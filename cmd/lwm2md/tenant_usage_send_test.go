package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/apiv1"
	"github.com/fiumaralabs/lwm2m/leshanapi"
	"github.com/fiumaralabs/lwm2m/link"
	"github.com/fiumaralabs/lwm2m/model"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

func TestTenantUsageCountsSendOnlyDay(t *testing.T) {
	devices, err := sqlite.Open(filepath.Join(t.TempDir(), "devices.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer devices.Close()
	id := server.Identity{Mode: server.ModePSK, PSKIdentity: "test-id"}
	now := time.Now().UTC()
	devices.Registrations().Add(&server.Registration{ID: "r", Endpoint: "sender", Identity: id, RegisteredAt: now.AddDate(0, 0, -2), LastUpdate: now, Lifetime: time.Hour, Objects: []link.Object{{ID: 3}}})
	const token = "lwm_platform_test"
	keys, err := apiv1.LoadKeys(strings.NewReader(fmt.Sprintf("key_platform sha256:%x platform", sha256.Sum256([]byte(token)))))
	if err != nil {
		t.Fatal(err)
	}
	models := server.NewModels(model.Default())
	srv, native, executor, dispatcher := newDaemonWithAdmission(server.Config{Schema: models.Schema, Store: devices.Registrations()}, leshanapi.New(leshanapi.Options{}), keys, false, apiv1.NewMemoryBootstrapSessionStore(), nil, nil, devices)
	putPSK(t, srv, "sender", id)
	defer srv.Close()
	defer executor.Close()
	defer dispatcher.Close()
	cf := lwm2m.FormatSenMLJSON
	mid := uint16(42)
	resp, after := srv.HandleUplink(receiptPeer{id: id}, &server.Message{Code: codes.POST, Path: "/dp", Format: &cf, MessageID: &mid, Payload: []byte(`[{"n":"/3/0/0","vs":"value"}]`)})
	if resp.Code != codes.Changed {
		t.Fatalf("send response = %v", resp.Code)
	}
	after()
	events, _, err := devices.Events().List("default", store.EventFilter{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].Type != "lwm2m.send" || events[0].Subject != "sender" {
		t.Fatalf("expected only the send event, got %+v", events)
	}
	day := events[0].Time.UTC().Format(time.DateOnly)
	emptyDay := events[0].Time.UTC().AddDate(0, 0, -1).Format(time.DateOnly)
	req := httptest.NewRequest(http.MethodGet, "/v1/tenants/default/usage", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	native.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("usage status %d: %s", w.Code, w.Body.String())
	}
	var usage struct {
		Daily map[string]struct {
			ActiveDevices int `json:"activeDevices"`
			Events        int `json:"events"`
		} `json:"daily"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &usage); err != nil {
		t.Fatal(err)
	}
	if d, ok := usage.Daily[day]; !ok || d.ActiveDevices != 1 || d.Events != 1 {
		t.Fatalf("send day %s = %+v (present %t), want one active device and event", day, d, ok)
	}
	if d, ok := usage.Daily[emptyDay]; ok && d.ActiveDevices != 0 {
		t.Fatalf("no-uplink day %s = %+v", emptyDay, d)
	}
}
