package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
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
)

func assertRecoveredCoverageIncomplete(t *testing.T, receipts *admission.SQLiteBindingStore, at time.Time) {
	t.Helper()
	ctx := context.Background()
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
	h := apiv1.New(apiv1.Options{Keys: keys, UplinkReceipts: receipts, UplinkWatermark: wm, Server: srv})
	path := fmt.Sprintf("/v1/uplink-receipt-coverage?from=%s&to=%s", at.Add(-time.Second).UTC().Format(time.RFC3339Nano), at.Add(time.Second).UTC().Format(time.RFC3339Nano))
	req := httptest.NewRequest("GET", path, nil)
	req.Header.Set("Authorization", "Bearer lwm_test_secret")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"complete":false`) || !strings.Contains(w.Body.String(), `"reason":"receipt_gap"`) {
		t.Fatalf("recovered coverage: %d %s", w.Code, w.Body.String())
	}
}

func TestUplinkLockTimeoutAtMinimumTimestampRetainsGap(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "db")
	hook, err := buildAdmissionHook(admissionSettings{URL: "https://example.com/v1/admission-decisions", Timeout: time.Second, RequestKeyRef: "request", ResponseKeyRef: "response"}, "sqlite:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hook.bindings.OpenRun(ctx); err != nil {
		t.Fatal(err)
	}
	st := &admittingRegistrations{hook: hook}
	for i := range st.uplinkLocks {
		st.uplinkLocks[i].Lock()
	}
	defer func() {
		for i := range st.uplinkLocks {
			st.uplinkLocks[i].Unlock()
		}
	}()
	at := time.Unix(0, -1<<63).UTC().Add(time.Second)
	id := server.Identity{Mode: server.ModePSK, PSKIdentity: "test-id"}
	_, err, _ = st.ProcessUplinkDetailed(&server.Registration{Endpoint: "e", Identity: id}, receiptPeer{id: id}, &server.Message{}, "send", at, func() error { t.Error("effect ran"); return nil })
	if err == nil {
		t.Fatal("expected timeout")
	}
	min := time.Unix(0, -1<<63).UTC()
	gaps, err := hook.bindings.ReceiptGaps(ctx, "default", min, min)
	if err != nil || len(gaps) == 0 {
		t.Fatalf("missing minimum pending gap: %v %v", gaps, err)
	}
	if err := hook.Close(); err != nil {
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
	gaps, err = reopened.ReceiptGaps(ctx, "default", min, min)
	if err != nil || len(gaps) == 0 {
		t.Fatalf("missing minimum recovered gap: %v %v", gaps, err)
	}
	assertRecoveredCoverageIncomplete(t, reopened, at)
}

func TestUplinkLookupFailureRejectsWhenGapCannotPersist(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "db")
	hook, err := buildAdmissionHook(admissionSettings{URL: "https://example.com/v1/admission-decisions", Timeout: time.Second, RequestKeyRef: "request", ResponseKeyRef: "response"}, "sqlite:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer hook.Close()
	if _, err := hook.bindings.OpenRun(ctx); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", sqliteTestDSN(path))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`ALTER TABLE admission_uplink_receipts RENAME TO hidden_uplink_receipts`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TRIGGER reject_lookup_gap BEFORE INSERT ON admission_receipt_gaps BEGIN SELECT RAISE(FAIL, 'injected gap failure'); END`); err != nil {
		t.Fatal(err)
	}
	id := server.Identity{Mode: server.ModePSK, PSKIdentity: "test-id"}
	st := &admittingRegistrations{hook: hook}
	mid := uint16(42)
	ran := false
	_, err, outcome := st.ProcessUplinkDetailed(&server.Registration{Endpoint: "e", Identity: id}, receiptPeer{id: id}, &server.Message{MessageID: &mid}, "send", time.Now(), func() error { ran = true; return nil })
	if ran || err == nil || outcome != "error" {
		t.Fatalf("effect=%v err=%v outcome=%s; want rejection before effect", ran, err, outcome)
	}
}

func TestUplinkLookupFailureGapSurvivesUncleanRestart(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "db")
	hook, err := buildAdmissionHook(admissionSettings{URL: "https://example.com/v1/admission-decisions", Timeout: time.Second, RequestKeyRef: "request", ResponseKeyRef: "response"}, "sqlite:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hook.bindings.OpenRun(ctx); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", sqliteTestDSN(path))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`ALTER TABLE admission_uplink_receipts RENAME TO hidden_uplink_receipts`); err != nil {
		t.Fatal(err)
	}
	id := server.Identity{Mode: server.ModePSK, PSKIdentity: "test-id"}
	st := &admittingRegistrations{hook: hook}
	mid := uint16(42)
	at := time.Now().Add(-time.Hour)
	ran := false
	_, err, _ = st.ProcessUplinkDetailed(&server.Registration{Endpoint: "e", Identity: id}, receiptPeer{id: id}, &server.Message{MessageID: &mid}, "send", at, func() error { ran = true; return nil })
	if !ran || err != nil {
		t.Fatalf("effect=%v err=%v", ran, err)
	}
	if _, err := db.Exec(`ALTER TABLE hidden_uplink_receipts RENAME TO admission_uplink_receipts`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := hook.Close(); err != nil {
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
	gaps, err := reopened.ReceiptGaps(ctx, "default", at, at)
	if err != nil || len(gaps) == 0 {
		t.Fatalf("lost lookup failure gap after unclean restart: gaps=%v err=%v", gaps, err)
	}
	assertRecoveredCoverageIncomplete(t, reopened, at)
}

func TestUplinkEffectFailureGapSurvivesEarlierTimestampRestart(t *testing.T) {
	for _, operation := range []string{"send", "notify"} {
		t.Run(operation, func(t *testing.T) { testUplinkEffectFailureGapSurvivesEarlierTimestampRestart(t, operation) })
	}
}

func testUplinkEffectFailureGapSurvivesEarlierTimestampRestart(t *testing.T, operation string) {
	t.Helper()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "db")
	hook, err := buildAdmissionHook(admissionSettings{URL: "https://example.com/v1/admission-decisions", Timeout: time.Second, RequestKeyRef: "request", ResponseKeyRef: "response"}, "sqlite:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hook.bindings.OpenRun(ctx); err != nil {
		t.Fatal(err)
	}
	id := server.Identity{Mode: server.ModePSK, PSKIdentity: "test-id"}
	st := &admittingRegistrations{hook: hook}
	at := time.Now().Add(-time.Hour)
	ran := false
	_, err, outcome := st.ProcessUplinkDetailed(&server.Registration{Endpoint: "e", Identity: id}, receiptPeer{id: id}, &server.Message{}, operation, at, func() error { ran = true; return errors.New("partial effect") })
	if !ran || err != nil || outcome != "error" {
		t.Fatalf("ran=%v err=%v outcome=%s", ran, err, outcome)
	}
	if err := hook.Close(); err != nil {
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
	gaps, err := reopened.ReceiptGaps(ctx, "default", at, at)
	if err != nil || len(gaps) == 0 {
		t.Fatalf("lost effect failure gap after restart: gaps=%v err=%v", gaps, err)
	}
	assertRecoveredCoverageIncomplete(t, reopened, at)
}
