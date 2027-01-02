package main

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/admission"
	"github.com/fiumaralabs/lwm2m/link"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

func TestUplinkBytesThroughHandlersRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	devices, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer devices.Close()
	id := server.Identity{Mode: server.ModePSK, PSKIdentity: "test-id"}
	devices.Registrations().Add(&server.Registration{ID: "r", Endpoint: "e", Version: "1.1", Identity: id, LastUpdate: time.Now(), Lifetime: time.Hour, Objects: []link.Object{{ID: 3}}})
	hook, err := buildAdmissionHook(admissionSettings{URL: "https://example.com/v1/admission-decisions", Timeout: time.Second, RequestKeyRef: "UNSET_REQUEST_KEY", ResponseKeyRef: "UNSET_RESPONSE_KEY"}, "sqlite:"+path)
	if err != nil {
		t.Fatal(err)
	}
	openReceiptRunForTest(t, hook)
	identity, err := admissionIdentity("e", id)
	if err != nil {
		t.Fatal(err)
	}
	if err := hook.bindings.GrandfatherIdentities(context.Background(), "default", []string{identity}); err != nil {
		t.Fatal(err)
	}
	srv := server.New(server.Config{Store: newAdmittingRegistrations(devices.Registrations(), hook)})
	putPSK(t, srv, "e", id)
	peer := &observeRecoveryPeer{receiptPeer: receiptPeer{id: id}}
	resp, after := srv.HandleUplink(peer, &server.Message{Code: codes.POST, Path: "/rd/r", Query: []string{"lt=3600"}})
	if after != nil {
		after()
	}
	if resp == nil || resp.Code != codes.Changed {
		t.Fatalf("update: %v", resp)
	}
	_, response, err := srv.Observe(context.Background(), "e", lwm2m.MustParsePath("/3/0/0"), server.ObserveOptions{})
	if err != nil || !response.Success() {
		t.Fatalf("observe: %v %v", response, err)
	}
	sendPayload := []byte(`[{"n":"/3/0/0","vs":"hello bytes"}]`)
	notifyPayload := []byte("notify bytes")
	mid1, mid2 := uint16(101), uint16(102)
	seq := uint32(1)
	senml, text := lwm2m.FormatSenMLJSON, lwm2m.FormatText
	send := &server.Message{Code: codes.POST, Path: "/dp", Format: &senml, MessageID: &mid1, Payload: sendPayload}
	notify := &server.Message{Code: codes.Content, Token: peer.token, MessageID: &mid2, Observe: &seq, Format: &text, Payload: notifyPayload}
	for i := 0; i < 2; i++ {
		resp, after = srv.HandleUplink(peer, send)
		if resp == nil || resp.Code != codes.Changed {
			t.Fatalf("send %d: %v", i, resp)
		}
		if after != nil {
			after()
		}
		if err := srv.AcceptNotification(peer, notify); err != nil {
			t.Fatalf("notify %d: %v", i, err)
		}
	}
	srv.Close()
	if err := hook.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := admission.OpenSQLiteBindingStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	rows, err := reopened.ListUplinkReceipts(context.Background(), "default", 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("receipts: %+v", rows)
	}
	want := map[string]int64{"send": int64(len(sendPayload)), "notify": int64(len(notifyPayload))}
	for _, row := range rows {
		if n, ok := want[row.Operation]; !ok || row.PayloadBytes != n {
			t.Errorf("receipt %+v want bytes %d", row, n)
		}
		delete(want, row.Operation)
	}
	if len(want) != 0 {
		t.Fatalf("missing operations: %v", want)
	}
}
