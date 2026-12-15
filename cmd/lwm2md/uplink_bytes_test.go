package main

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/admission"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
)

func TestUplinkPayloadBytesPersist(t *testing.T) {
	path := filepath.Join(t.TempDir(), "devices.db")
	devices, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer devices.Close()
	hook, err := buildAdmissionHook(admissionSettings{URL: "https://example.com/v1/admission-decisions", Timeout: time.Second, RequestKeyRef: "UNSET_REQUEST_KEY", ResponseKeyRef: "UNSET_RESPONSE_KEY"}, "sqlite:"+path)
	if err != nil {
		t.Fatal(err)
	}
	openReceiptRunForTest(t, hook)
	id := server.Identity{Mode: server.ModePSK, PSKIdentity: "test-id"}
	identity, err := admissionIdentity("e", id)
	if err != nil {
		t.Fatal(err)
	}
	if err := hook.bindings.GrandfatherIdentities(context.Background(), "default", []string{identity}); err != nil {
		t.Fatal(err)
	}
	st := newAdmittingRegistrations(devices.Registrations(), hook)
	reg := &server.Registration{Endpoint: "e", Identity: id}
	for i, op := range []string{"send", "notify"} {
		mid := uint16(i + 1)
		msg := &server.Message{MessageID: &mid, Payload: []byte("abcde")}
		for _, want := range []string{"recorded", "duplicate"} {
			_, err, outcome := st.ProcessUplinkKeyed(reg, receiptPeer{id: id}, msg, op, time.Now(), func(string) error { return nil })
			if err != nil || outcome != want {
				t.Fatalf("%s: %s %v", op, outcome, err)
			}
			msg.Payload = []byte("different retransmission bytes")
		}
	}
	if err := hook.Close(); err != nil {
		t.Fatal(err)
	}
	store, err := admission.OpenSQLiteBindingStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	rows, err := store.ListUplinkReceipts(context.Background(), "default", 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("receipts: %d", len(rows))
	}
	for _, row := range rows {
		b, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		var value map[string]any
		if err := json.Unmarshal(b, &value); err != nil {
			t.Fatal(err)
		}
		if value["payload_bytes"] != float64(5) {
			t.Fatalf("%s receipt payload_bytes: %v", row.Operation, value["payload_bytes"])
		}
	}
}
