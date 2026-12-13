package main

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/admission"
	"github.com/fiumaralabs/lwm2m/server"
)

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
}

func TestUplinkEffectFailureGapSurvivesEarlierTimestampRestart(t *testing.T) {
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
	_, err, outcome := st.ProcessUplinkDetailed(&server.Registration{Endpoint: "e", Identity: id}, receiptPeer{id: id}, &server.Message{}, "send", at, func() error { ran = true; return errors.New("partial effect") })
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
}
