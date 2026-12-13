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

func TestReceiptCoverageUncleanRestartAfterClockRollback(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "db")
	devices, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer devices.Close()
	id := server.Identity{Mode: server.ModePSK, PSKIdentity: "test-id"}
	devices.Registrations().Add(&server.Registration{ID: "r", Endpoint: "e", Identity: id})
	hook, err := buildAdmissionHook(admissionSettings{URL: "https://example.com/v1/admission-decisions", Timeout: time.Second, RequestKeyRef: "UNSET_REQUEST_KEY", ResponseKeyRef: "UNSET_RESPONSE_KEY"}, "sqlite:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = hook.bindings.OpenRun(ctx); err != nil {
		t.Fatal(err)
	}
	st := newAdmittingRegistrations(devices.Registrations(), hook)
	reg, _ := st.ByID("r")
	at := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	// A previously acknowledged failed effect has a durable high-water witness.
	_, err, _ = st.ProcessUplinkDetailed(reg, receiptPeer{id: id}, &server.Message{}, "notify", at, func() error { return errors.New("effect failed") })
	if err != nil {
		t.Fatalf("earlier uplink rejected: %v", err)
	}
	writer, err := sql.Open("sqlite", sqliteTestDSN(path))
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	var tx *sql.Tx
	failedAt := at.Add(time.Minute)
	_, err, _ = st.ProcessUplinkDetailed(reg, receiptPeer{id: id}, &server.Message{}, "notify", failedAt, func() error {
		var e error
		tx, e = writer.Begin()
		if e != nil {
			t.Fatal(e)
		}
		if _, e = tx.Exec(`UPDATE admission_receipt_runs SET closed=closed WHERE 0`); e != nil {
			t.Fatal(e)
		}
		return errors.New("effect failed")
	})
	if err == nil {
		t.Fatal("uplink acknowledged despite failed pending-gap high-water write")
	}
	if _, ok := st.ByID("r"); !ok {
		t.Fatal("registration removed after write failure")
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
	if _, err := reopened.OpenRun(ctx); err != nil {
		t.Fatal(err)
	}
	gaps, err := reopened.ReceiptGaps(ctx, "default", at, at)
	if err != nil || len(gaps) == 0 {
		t.Fatalf("acknowledged uplink missing recovered gap: gaps=%v err=%v", gaps, err)
	}
}
