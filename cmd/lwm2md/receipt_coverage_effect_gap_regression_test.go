package main

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
)

func TestReceiptCoverageEffectFailureMustLeaveGap(t *testing.T) {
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
	defer hook.Close()
	st := newAdmittingRegistrations(devices.Registrations(), hook)
	reg, _ := st.ByID("r")
	at := time.Now().UTC()
	mid := uint16(42)
	_, err, outcome := st.ProcessUplinkDetailed(reg, receiptPeer{id: id}, &server.Message{MessageID: &mid}, "notify", at, func() error { return errors.New("effect failed") })
	if err != nil || outcome != "error" {
		t.Fatalf("err=%v outcome=%s", err, outcome)
	}
	receipts, err := hook.bindings.ListUplinkReceipts(context.Background(), "default", 0, 10)
	if err != nil || len(receipts) != 0 {
		t.Fatalf("receipts=%v err=%v", receipts, err)
	}
	gaps, err := hook.bindings.ReceiptGaps(context.Background(), "default", at, at)
	if err != nil {
		t.Fatal(err)
	}
	if len(gaps) == 0 {
		t.Fatal("accepted uplink with failed effect has no receipt and no coverage gap")
	}
}
