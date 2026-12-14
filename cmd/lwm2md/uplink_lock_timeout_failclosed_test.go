package main

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/server"
)

func TestUplinkLockTimeoutGapFailureDoesNotApplyEffect(t *testing.T) {
	hook, err := buildAdmissionHook(admissionSettings{URL: "https://example.com/v1/admission-decisions", Timeout: time.Second, RequestKeyRef: "UNSET_REQUEST_KEY", ResponseKeyRef: "UNSET_RESPONSE_KEY"}, "sqlite:"+filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hook.bindings.OpenRun(context.Background()); err != nil {
		t.Fatal(err)
	}
	// Make the gap's durable run advancement fail after the lock timeout.
	if err := hook.Close(); err != nil {
		t.Fatal(err)
	}
	st := &admittingRegistrations{hook: hook}
	for i := range st.uplinkLocks {
		st.uplinkLocks[i].Lock()
	}
	defer func() {
		for i := range st.uplinkLocks {
			st.uplinkLocks[i].Unlock()
		}
	}()
	id := server.Identity{Mode: server.ModePSK, PSKIdentity: "test"}
	effects := 0
	fresh, err, outcome := st.ProcessUplinkDetailed(&server.Registration{Endpoint: "e", Identity: id}, receiptPeer{id: id}, &server.Message{}, "send", time.Now(), func() error { effects++; return nil })
	if err == nil || !strings.Contains(err.Error(), "cannot advance gap recovery") || fresh || effects != 0 || outcome != "error" {
		t.Fatalf("fresh=%v err=%v effects=%d outcome=%q", fresh, err, effects, outcome)
	}
}
