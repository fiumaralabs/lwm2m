package main

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/link"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

func TestSendReceiptCrashBeforeEffect(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	id := server.Identity{Mode: server.ModePSK, PSKIdentity: "test-id"}
	now := time.Now()
	devices, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	devices.Registrations().Add(&server.Registration{ID: "r", Endpoint: "e", Identity: id, LastUpdate: now, Lifetime: time.Hour, Objects: []link.Object{{ID: 3}}})
	if err := devices.Close(); err != nil {
		t.Fatal(err)
	}
	events := 0
	crash := true
	start := func() (*server.Server, func()) {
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
				if crash {
					panic("crash before effect")
				}
				events++
			}
		}})
		putPSK(t, s, "e", id)
		return s, func() { s.Close(); hook.Close(); devices.Close() }
	}
	cf := lwm2m.FormatSenMLJSON
	mid := uint16(42)
	msg := &server.Message{Code: codes.POST, Path: "/dp", Format: &cf, MessageID: &mid, Payload: []byte(`[{"n":"/3/0/0","vs":"value"}]`)}
	peer := receiptPeer{id: id}
	s, stop := start()
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("expected interrupted effect")
			}
		}()
		s.HandleUplink(peer, msg)
	}()
	// Simulate process death while the effect is running, before receipt commit.
	stop()
	crash = false
	s, stop = start()
	defer stop()
	resp, after := s.HandleUplink(peer, msg)
	after()
	if resp.Code != codes.Changed || events != 1 {
		t.Fatalf("retransmission response=%v events=%d, want one SendReceived", resp.Code, events)
	}
	resp, after = s.HandleUplink(peer, msg)
	after()
	if resp.Code != codes.Changed || events != 1 {
		t.Fatalf("duplicate response=%v events=%d", resp.Code, events)
	}
}
