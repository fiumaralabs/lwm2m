package main

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/admission"
	"github.com/fiumaralabs/lwm2m/apiv1"
	"github.com/fiumaralabs/lwm2m/leshanapi"
	"github.com/fiumaralabs/lwm2m/link"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

func TestUplinkInitialReservationFaultAfterRollback(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "db")
	devices, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer devices.Close()
	bindings, err := admission.OpenSQLiteBindingStore(path)
	if err != nil {
		t.Fatal(err)
	}
	prior := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	if err := bindings.GrandfatherIdentities(ctx, "other", []string{"old"}); err != nil {
		t.Fatal(err)
	}
	if _, err := bindings.RecordCompletedUplink(ctx, "other", "old", "", "send", prior); err != nil {
		t.Fatal(err)
	}
	run, err := bindings.OpenRun(ctx)
	if err != nil {
		t.Fatal(err)
	}
	floor, err := uplinkClockFloor(&admissionHook{bindings: bindings})
	if err != nil {
		t.Fatal(err)
	}
	if run.Floor().After(floor) {
		floor = run.Floor()
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec(`CREATE TRIGGER reservation_fault BEFORE UPDATE OF high_water_ns ON admission_receipt_runs BEGIN SELECT RAISE(FAIL, 'fault'); END`); err != nil {
		t.Fatal(err)
	}
	id := server.Identity{Mode: server.ModePSK, PSKIdentity: "test-id"}
	devices.Registrations().Add(&server.Registration{ID: "r", Endpoint: "e", Identity: id, LastUpdate: prior, Lifetime: 24 * time.Hour, Objects: []link.Object{{ID: 3}}})
	hook := &admissionHook{bindings: bindings}
	srv, _, executor, dispatcher := newDaemonWithAdmission(server.Config{Store: devices.Registrations(), Now: func() time.Time { return prior.Add(time.Second) }, UplinkClockFloor: floor}, leshanapi.New(leshanapi.Options{}), apiv1.Keys{}, false, apiv1.NewMemoryBootstrapSessionStore(), nil, hook, devices)
	cf, mid := lwm2m.FormatSenMLJSON, uint16(42)
	resp, after := srv.HandleUplink(receiptPeer{id: id}, &server.Message{Code: codes.POST, Path: "/dp", Format: &cf, MessageID: &mid, Payload: []byte(`[{"n":"/3/0/0","vs":"value"}]`)})
	after()
	if resp.Code != codes.Changed {
		t.Fatalf("send response %v", resp.Code)
	}
	dispatcher.Close()
	executor.Close()
	srv.Close()
	if _, err = db.Exec(`DROP TRIGGER reservation_fault`); err != nil {
		t.Fatal(err)
	}
	if err = bindings.Close(); err != nil {
		t.Fatal(err)
	}
	bindings, err = admission.OpenSQLiteBindingStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer bindings.Close()
	if _, err = bindings.OpenRun(ctx); err != nil {
		t.Fatal(err)
	}
	gaps, err := bindings.ReceiptGaps(ctx, "default", prior, prior)
	if err != nil || len(gaps) == 0 {
		t.Fatalf("accepted timestamp %v not covered: %v %v", prior, gaps, err)
	}
}

func TestUplinkClockRestartFloor(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	devices, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer devices.Close()
	prior := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	bindings, err := admission.OpenSQLiteBindingStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if empty, err := uplinkClockFloor(&admissionHook{bindings: bindings}); err != nil || !empty.IsZero() {
		t.Fatalf("empty floor %v, err %v", empty, err)
	}
	if err := bindings.GrandfatherIdentities(context.Background(), "other", []string{"old"}); err != nil {
		t.Fatal(err)
	}
	if _, err := bindings.RecordCompletedUplink(context.Background(), "other", "old", "", "send", prior); err != nil {
		t.Fatal(err)
	}
	if err := bindings.Close(); err != nil {
		t.Fatal(err)
	}
	bindings, err = admission.OpenSQLiteBindingStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer bindings.Close()
	floor, err := uplinkClockFloor(&admissionHook{bindings: bindings})
	if err != nil {
		t.Fatal(err)
	}
	if !floor.Equal(prior) {
		t.Fatalf("floor %v want %v", floor, prior)
	}
	id := server.Identity{Mode: server.ModePSK, PSKIdentity: "test-id"}
	devices.Registrations().Add(&server.Registration{ID: "r", Endpoint: "e", Identity: id, LastUpdate: prior, Lifetime: 24 * time.Hour, Objects: []link.Object{{ID: 3}}})
	hook := &admissionHook{bindings: bindings}
	srv, _, executor, dispatcher := newDaemonWithAdmission(server.Config{Store: devices.Registrations(), Now: func() time.Time { return prior.Add(-time.Hour) }, UplinkClockFloor: floor}, leshanapi.New(leshanapi.Options{}), apiv1.Keys{}, false, apiv1.NewMemoryBootstrapSessionStore(), nil, hook, devices)
	defer srv.Close()
	defer executor.Close()
	defer dispatcher.Close()
	cf := lwm2m.FormatSenMLJSON
	mid := uint16(42)
	resp, after := srv.HandleUplink(receiptPeer{id: id}, &server.Message{Code: codes.POST, Path: "/dp", Format: &cf, MessageID: &mid, Payload: []byte(`[{"n":"/3/0/0","vs":"value"}]`)})
	after()
	if resp.Code != codes.Changed {
		t.Fatalf("send response %v", resp.Code)
	}
	rows, err := bindings.ListUplinkReceipts(context.Background(), "default", 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].AcceptedAt.Before(prior) {
		t.Fatalf("receipts %+v, want one >= %v", rows, prior)
	}
}
