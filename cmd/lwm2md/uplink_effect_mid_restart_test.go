package main

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/admission"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
)

func TestNotifyMIDEffectFailureCoverageAfterUncleanRestart(t *testing.T) {
	for _, tc := range []struct {
		name   string
		offset time.Duration
	}{
		{"earlier_acceptance", -time.Hour},
		{"acceptance_later_than_restart_clock", time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) { testNotifyMIDEffectFailureCoverageAfterUncleanRestart(t, tc.offset) })
	}
}

func testNotifyMIDEffectFailureCoverageAfterUncleanRestart(t *testing.T, offset time.Duration) {
	t.Helper()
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
	id := server.Identity{Mode: server.ModePSK, PSKIdentity: "test-id"}
	st := newAdmittingRegistrations(devices.Registrations(), hook)
	at := time.Now().UTC().Add(offset)
	mid := uint16(42)
	ran := false
	_, err, outcome := st.ProcessUplinkKeyed(&server.Registration{Endpoint: "e", Identity: id}, receiptPeer{id: id}, &server.Message{MessageID: &mid}, "notify", at, func(key string) error {
		ran = true
		if key == "" {
			t.Error("missing key")
		}
		return errors.New("partial effect")
	})
	if !ran || err != nil || outcome != "error" {
		t.Fatalf("ran=%v err=%v outcome=%s", ran, err, outcome)
	}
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
