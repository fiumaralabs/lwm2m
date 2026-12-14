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

func TestNotifyMIDLookupFailureCoverageAfterUncleanRestart(t *testing.T) {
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
	if _, err = hook.bindings.OpenRun(ctx); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", sqliteTestDSN(path))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`ALTER TABLE admission_uplink_receipts RENAME TO hidden_uplink_receipts`); err != nil {
		t.Fatal(err)
	}
	id := server.Identity{Mode: server.ModePSK, PSKIdentity: "test-id"}
	st := newAdmittingRegistrations(devices.Registrations(), hook)
	mid := uint16(42)
	at := time.Now().UTC().Add(-time.Hour)
	ran := false
	_, processErr, _ := st.ProcessUplinkKeyed(&server.Registration{Endpoint: "e", Identity: id}, receiptPeer{id: id}, &server.Message{MessageID: &mid}, "notify", at, func(key string) error {
		ran = true
		var count int
		err := db.QueryRow(`SELECT count(*) FROM admission_receipt_gaps WHERE tenant_id=? AND from_ns=? AND to_ns=? AND reason='receipt_lookup_failed'`, "default", at.UnixNano(), at.UnixNano()).Scan(&count)
		if err != nil || count != 1 {
			t.Errorf("durable gap before effect: count=%d err=%v", count, err)
		}
		if key == "" {
			t.Error("missing key")
		}
		return nil
	})
	if !ran || processErr != nil {
		t.Fatalf("ran=%v err=%v", ran, processErr)
	}
	if _, err = db.Exec(`ALTER TABLE hidden_uplink_receipts RENAME TO admission_uplink_receipts`); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	// Close handles only: intentionally leave the run open and do not flush gaps.
	if err = hook.Close(); err != nil {
		t.Fatal(err)
	}
	if err = devices.Close(); err != nil {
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
	assertRecoveredCoverageIncomplete(t, reopened, at)
}
