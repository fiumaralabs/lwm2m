package main

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/server"
)

func TestUplinkLockTimeoutPublishesGap(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	hook, err := buildAdmissionHook(admissionSettings{URL: "https://example.com/v1/admission-decisions", Timeout: time.Second, RequestKeyRef: "UNSET_REQUEST_KEY", ResponseKeyRef: "UNSET_RESPONSE_KEY"}, "sqlite:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer hook.Close()
	st := &admittingRegistrations{hook: hook}
	for i := range st.uplinkLocks {
		st.uplinkLocks[i].Lock()
	}
	defer func() {
		for i := range st.uplinkLocks {
			st.uplinkLocks[i].Unlock()
		}
	}()
	at := time.Now().UTC()
	id := server.Identity{Mode: server.ModePSK, PSKIdentity: "test"}
	done := make(chan error, 1)
	go func() {
		_, err, _ := st.ProcessUplinkDetailed(&server.Registration{Endpoint: "e", Identity: id}, receiptPeer{id: id}, &server.Message{}, "send", at, func() error { t.Error("effect ran after lock timeout"); return nil })
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("expected lock timeout")
		}
	case <-time.After(7 * time.Second):
		t.Fatal("receipt waited beyond lock deadline")
	}
	gaps, err := hook.bindings.ReceiptGaps(context.Background(), "default", at, at)
	if err != nil || len(gaps) == 0 {
		t.Fatalf("missing timeout gap: %v %v", gaps, err)
	}
}
