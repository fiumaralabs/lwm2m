package main

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store"
	"github.com/fiumaralabs/lwm2m/store/memory"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
)

type failingUplinkEvents struct {
	store.Events
	fail     bool
	attempts int
}

func (s *failingUplinkEvents) Append(tenant, kind, device string, data json.RawMessage) (store.Event, error) {
	s.attempts++
	if s.fail {
		return store.Event{}, errors.New("event storage failed")
	}
	return s.Events.Append(tenant, kind, device, data)
}

func TestUplinkEventFailureDoesNotCommitReceipt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	id := server.Identity{Mode: server.ModePSK, PSKIdentity: "test-id"}
	devices, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer devices.Close()
	devices.Registrations().Add(&server.Registration{ID: "r", Endpoint: "e", Identity: id})
	hook, err := buildAdmissionHook(admissionSettings{URL: "https://example.com/v1/admission-decisions", Timeout: time.Second, RequestKeyRef: "UNSET_REQUEST_KEY", ResponseKeyRef: "UNSET_RESPONSE_KEY"}, "sqlite:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer hook.Close()
	if _, err := hook.bindings.OpenRun(context.Background()); err != nil {
		t.Fatal(err)
	}
	st := newAdmittingRegistrations(devices.Registrations(), hook)
	reg, _ := st.ByID("r")
	mid := uint16(42)
	msg := &server.Message{MessageID: &mid}
	peer := receiptPeer{id: id}
	events := &failingUplinkEvents{Events: &memory.Events{}, fail: true}
	effect := func() error { _, err := events.Append("default", "lwm2m.send", "e", nil); return err }
	if _, err := st.ProcessUplink(reg, peer, msg, "send", time.Now(), effect); err != nil {
		t.Fatal(err)
	}
	events.fail = false
	if _, err := st.ProcessUplink(reg, peer, msg, "send", time.Now(), effect); err != nil {
		t.Fatal(err)
	}
	if events.attempts != 2 {
		t.Fatalf("event effect attempts = %d, want 2 after storage failure", events.attempts)
	}
}
