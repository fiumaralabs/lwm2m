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
	"github.com/fiumaralabs/lwm2m/store/sqlite"
)

func TestNotifyReceiptWriteFailureDuringShutdownSurvivesRestart(t *testing.T) {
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
	if _, err := db.Exec(`CREATE TRIGGER reject_shutdown_receipt BEFORE INSERT ON admission_uplink_receipts WHEN NEW.kind='effect_completed' BEGIN SELECT RAISE(FAIL, 'injected completed failure'); END`); err != nil {
		t.Fatal(err)
	}
	st := newAdmittingRegistrations(devices.Registrations(), hook)
	at := time.Now().UTC().Add(-time.Hour)
	mid := uint16(42)
	entered, release := make(chan struct{}), make(chan struct{})
	result := make(chan error, 1)
	go func() {
		_, err, _ := st.ProcessUplinkKeyed(&server.Registration{Endpoint: "e", Identity: id}, receiptPeer{id: id}, &server.Message{MessageID: &mid}, "notify", at, func(string) error { close(entered); <-release; return nil })
		result <- err
	}()
	<-entered
	if err := run.CloseRun(ctx); !errors.Is(err, admission.ErrReceiptRunBusy) {
		close(release)
		<-result
		t.Fatalf("close while effect in flight: %v", err)
	}
	close(release)
	if err := <-result; err == nil {
		t.Fatal("expected completed receipt failure")
	}
	if err := run.CloseRun(ctx); !errors.Is(err, admission.ErrReceiptRunBusy) {
		t.Fatalf("close with pending failure: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := hook.Close(); err != nil {
		t.Fatal(err)
	}
	if err := devices.Close(); err != nil {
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
	assertRecoveredCoverageIncomplete(t, reopened, at)
}
