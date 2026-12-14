package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/admission"
	"github.com/fiumaralabs/lwm2m/apiv1"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store/memory"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
)

func TestNotifyCleanupFailureCleanRestartKeepsCoverage(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "db")
	devices, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	hook, err := buildAdmissionHook(admissionSettings{URL: "https://example.com/v1/admission-decisions", Timeout: time.Second, RequestKeyRef: "request", ResponseKeyRef: "response"}, "sqlite:"+path)
	if err != nil {
		t.Fatal(err)
	}
	run, err := hook.bindings.OpenRun(ctx)
	if err != nil {
		t.Fatal(err)
	}
	id := server.Identity{Mode: server.ModePSK, PSKIdentity: "test-id"}
	identity, err := admissionIdentity("e", id)
	if err != nil {
		t.Fatal(err)
	}
	if err := hook.bindings.GrandfatherIdentities(ctx, "default", []string{identity}); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC().Truncate(time.Second)
	mid := uint16(42)
	st := newAdmittingRegistrations(devices.Registrations(), hook)
	ran := false
	_, processErr, outcome := st.ProcessUplinkKeyed(&server.Registration{Endpoint: "e", Identity: id}, receiptPeer{id: id}, &server.Message{MessageID: &mid}, "notify", at, func(key string) error {
		ran = true
		if key == "" {
			t.Error("missing key")
		}
		_, err := db.Exec(`CREATE TRIGGER reject_cleanup_clean BEFORE DELETE ON notify_pending_receipts BEGIN SELECT RAISE(FAIL, 'injected cleanup failure'); END`)
		return err
	})
	if !ran || processErr == nil || outcome != "error" {
		t.Fatalf("ran=%v err=%v outcome=%q", ran, processErr, outcome)
	}
	if err := run.CloseRun(ctx); err != nil {
		t.Fatalf("clean close: %v", err)
	}
	if err := hook.Close(); err != nil {
		t.Fatal(err)
	}
	if err := devices.Close(); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := admission.OpenSQLiteBindingStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if _, err := reopened.OpenRun(ctx); err != nil {
		t.Fatal(err)
	}
	db, err = sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var receipts, pending int
	if err := db.QueryRow(`SELECT count(*) FROM admission_uplink_receipts WHERE kind='effect_completed'`).Scan(&receipts); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM notify_pending_receipts`).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if receipts != 1 || pending != 1 {
		t.Fatalf("receipts=%d pending=%d", receipts, pending)
	}
	wm := &memory.UplinkWatermark{}
	if err := wm.AdvanceUplinkWatermark(ctx, at.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := wm.AdvanceUplinkWatermark(ctx, at.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	srv := server.New(server.Config{})
	defer srv.Close()
	keys, err := apiv1.LoadKeys(strings.NewReader(fmt.Sprintf("key_test sha256:%x devices:read", sha256.Sum256([]byte("lwm_test_secret")))))
	if err != nil {
		t.Fatal(err)
	}
	h := apiv1.New(apiv1.Options{Keys: keys, UplinkReceipts: reopened, UplinkWatermark: wm, Server: srv})
	query := fmt.Sprintf("/v1/uplink-receipt-coverage?from=%s&to=%s", at.Add(-time.Second).Format(time.RFC3339Nano), at.Add(time.Second).Format(time.RFC3339Nano))
	req := httptest.NewRequest("GET", query, nil)
	req.Header.Set("Authorization", "Bearer lwm_test_secret")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"complete":true`) {
		t.Fatalf("coverage: %d %s", w.Code, w.Body.String())
	}
}
