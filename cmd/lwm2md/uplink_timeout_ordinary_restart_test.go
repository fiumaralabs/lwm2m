package main

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/admission"
	"github.com/fiumaralabs/lwm2m/server"
)

func TestUplinkTimeoutEarlierIntervalSurvivesUncleanRestart(t *testing.T) {
	testUplinkTimeoutEarlierIntervalSurvivesUncleanRestart(t, "send", &server.Message{})
}

func TestNotifyMIDLockTimeoutEarlierIntervalSurvivesUncleanRestart(t *testing.T) {
	mid := uint16(42)
	testUplinkTimeoutEarlierIntervalSurvivesUncleanRestart(t, "notify", &server.Message{MessageID: &mid})
}

func testUplinkTimeoutEarlierIntervalSurvivesUncleanRestart(t *testing.T, operation string, message *server.Message) {
	t.Helper()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "db")
	hook, err := buildAdmissionHook(admissionSettings{URL: "https://example.com/v1/admission-decisions", Timeout: time.Second, RequestKeyRef: "request", ResponseKeyRef: "response"}, "sqlite:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = hook.bindings.OpenRun(ctx); err != nil {
		t.Fatal(err)
	}
	st := &admittingRegistrations{hook: hook}
	for i := range st.uplinkLocks {
		st.uplinkLocks[i].Lock()
	}
	at := time.Now().UTC().Add(-time.Hour)
	id := server.Identity{Mode: server.ModePSK, PSKIdentity: "test-id"}
	_, err, _ = st.ProcessUplinkDetailed(&server.Registration{Endpoint: "e", Identity: id}, receiptPeer{id: id}, message, operation, at, func() error { t.Error("effect ran"); return nil })
	for i := range st.uplinkLocks {
		st.uplinkLocks[i].Unlock()
	}
	if err == nil {
		t.Fatal("expected timeout")
	}
	if err = hook.Close(); err != nil {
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
	assertRecoveredCoverageIncomplete(t, reopened, at.Add(-200*time.Second))
}
