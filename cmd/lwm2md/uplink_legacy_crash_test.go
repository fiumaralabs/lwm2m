package main

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/link"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

func TestLegacySendReceiptBeforeEffectRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	id := server.Identity{Mode: server.ModePSK, PSKIdentity: "test-id"}
	now := time.Now()
	devices, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	devices.Registrations().Add(&server.Registration{ID: "r", Endpoint: "e", Identity: id, LastUpdate: now, Lifetime: time.Hour, Objects: []link.Object{{ID: 3}}})
	devices.Close()
	events := 0
	start := func() (*admittingRegistrations, *server.Server, func()) {
		devices, err := sqlite.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		hook, err := buildAdmissionHook(admissionSettings{URL: "https://example.com/v1/admission-decisions", Timeout: time.Second, RequestKeyRef: "UNSET_REQUEST_KEY", ResponseKeyRef: "UNSET_RESPONSE_KEY"}, "sqlite:"+path)
		if err != nil {
			t.Fatal(err)
		}
		openReceiptRunForTest(t, hook)
		st := newAdmittingRegistrations(devices.Registrations(), hook)
		s := server.New(server.Config{Store: st, OnEvent: func(e server.Event) {
			if _, ok := e.(server.SendReceived); ok {
				events++
			}
		}})
		putPSK(t, s, "e", id)
		return st, s, func() { s.Close(); hook.Close(); devices.Close() }
	}
	mid := uint16(42)
	cf := lwm2m.FormatSenMLJSON
	msg := &server.Message{Code: codes.POST, Path: "/dp", Format: &cf, MessageID: &mid, Payload: []byte(`[{"n":"/3/0/0","vs":"value"}]`)}
	peer := receiptPeer{id: id}
	st, _, stop := start()
	reg, _ := st.ByID("r")
	if fresh, err := st.RecordUplink(reg, peer, msg, "send", now); err != nil || !fresh {
		t.Fatalf("legacy receipt: fresh=%v err=%v", fresh, err)
	}
	stop()
	_, s, stop := start()
	for i := 0; i < 2; i++ {
		resp, after := s.HandleUplink(peer, msg)
		after()
		if resp.Code != codes.Changed || events != 1 {
			t.Fatalf("retransmission %d response=%v events=%d, want one SendReceived", i, resp.Code, events)
		}
	}
	stop()
	_, s, stop = start()
	defer stop()
	resp, after := s.HandleUplink(peer, msg)
	after()
	if resp.Code != codes.Changed || events != 1 {
		t.Fatalf("restart retransmission response=%v events=%d", resp.Code, events)
	}
	db, err := sql.Open("sqlite", sqliteTestDSN(path))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM admission_uplink_receipts WHERE operation='send'`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("receipt count=%d, want 1; err=%v", count, err)
	}
}
