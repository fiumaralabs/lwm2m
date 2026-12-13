package main

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/admission"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
)

func TestLegacyNotifyReceiptFailureFailsClosed(t *testing.T) {
	hook, err := buildAdmissionHook(admissionSettings{URL: "https://example.com/v1/admission-decisions", Timeout: time.Second, RequestKeyRef: "request", ResponseKeyRef: "response"}, "sqlite::memory:")
	if err != nil {
		t.Fatal(err)
	}
	id := server.Identity{Mode: server.ModePSK, PSKIdentity: "test-id"}
	st := &admittingRegistrations{hook: hook}
	if err := hook.Close(); err != nil {
		t.Fatal(err)
	}
	_, err = st.RecordUplink(&server.Registration{Endpoint: "e", Identity: id}, receiptPeer{id: id}, &server.Message{}, "notify", time.Now())
	if err == nil {
		t.Fatal("legacy notify acknowledged a failed receipt write")
	}
}

func TestInMemoryCompletedWriteFailureFailsClosed(t *testing.T) {
	hook, err := buildAdmissionHook(admissionSettings{URL: "https://example.com/v1/admission-decisions", Timeout: time.Second, RequestKeyRef: "request", ResponseKeyRef: "response"}, "sqlite::memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer hook.Close()
	if _, err := hook.bindings.OpenRun(context.Background()); err != nil {
		t.Fatal(err)
	}
	id := server.Identity{Mode: server.ModePSK, PSKIdentity: "test-id"}
	st := &admittingRegistrations{hook: hook}
	ran := false
	at := time.Now().Add(time.Hour)
	_, err, outcome := st.ProcessUplinkDetailed(&server.Registration{Endpoint: "e", Identity: id}, receiptPeer{id: id}, &server.Message{}, "send", at, func() error { ran = true; return nil })
	if !ran || err == nil || outcome != "error" {
		t.Fatalf("effect=%v err=%v outcome=%s; want failed closed", ran, err, outcome)
	}
	gaps, gapErr := hook.bindings.ReceiptGaps(context.Background(), "default", at, at)
	if gapErr != nil || len(gaps) != 1 {
		t.Fatalf("missing in-memory gap: gaps=%v err=%v", gaps, gapErr)
	}
}

func TestInMemoryMissingRunFailsBeforeEffect(t *testing.T) {
	hook, err := buildAdmissionHook(admissionSettings{URL: "https://example.com/v1/admission-decisions", Timeout: time.Second, RequestKeyRef: "request", ResponseKeyRef: "response"}, "sqlite::memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer hook.Close()
	id := server.Identity{Mode: server.ModePSK, PSKIdentity: "test-id"}
	st := &admittingRegistrations{hook: hook}
	ran := false
	_, err, outcome := st.ProcessUplinkDetailed(&server.Registration{Endpoint: "e", Identity: id}, receiptPeer{id: id}, &server.Message{}, "send", time.Now(), func() error { ran = true; return nil })
	if ran || err == nil || outcome != "error" {
		t.Fatalf("effect=%v err=%v outcome=%s; want rejection before effect", ran, err, outcome)
	}
}

func TestReceiptCoverageCompletedWriteFailureAfterClockRollback(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "db")
	devices, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer devices.Close()
	id := server.Identity{Mode: server.ModePSK, PSKIdentity: "test-id"}
	devices.Registrations().Add(&server.Registration{ID: "r", Endpoint: "e", Identity: id})
	hook, err := buildAdmissionHook(admissionSettings{URL: "https://example.com/v1/admission-decisions", Timeout: time.Second, RequestKeyRef: "request", ResponseKeyRef: "response"}, "sqlite:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = hook.bindings.OpenRun(ctx); err != nil {
		t.Fatal(err)
	}
	st := newAdmittingRegistrations(devices.Registrations(), hook)
	reg, _ := st.ByID("r")
	at := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	writer, err := sql.Open("sqlite", sqliteTestDSN(path))
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	var tx *sql.Tx
	effectRan := false
	_, processErr, _ := st.ProcessUplinkDetailed(reg, receiptPeer{id: id}, &server.Message{}, "notify", at, func() error {
		effectRan = true
		var e error
		tx, e = writer.Begin()
		if e != nil {
			t.Fatal(e)
		}
		if _, e = tx.Exec(`UPDATE admission_receipt_runs SET closed=closed WHERE 0`); e != nil {
			t.Fatal(e)
		}
		return nil
	})
	if !effectRan {
		t.Fatal("effect did not run")
	}
	if err := tx.Rollback(); err != nil {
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
	if _, err = reopened.OpenRun(ctx); err != nil {
		t.Fatal(err)
	}
	gaps, err := reopened.ReceiptGaps(ctx, "default", at, at)
	if err != nil {
		t.Fatal(err)
	}
	if processErr == nil {
		t.Fatal("receipt commit failure was acknowledged")
	}
	if len(gaps) == 0 {
		t.Fatal("no recovered gap at clamped timestamp after receipt commit failure")
	}
	assertRecoveredCoverageIncomplete(t, reopened, at)
}
