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

func TestReceiptRunCannotCloseWhileUplinkEffectRuns(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	devices, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer devices.Close()
	hook, err := buildAdmissionHook(admissionSettings{URL: "https://example.com/v1/admission-decisions", Timeout: time.Second, RequestKeyRef: "UNSET_REQUEST_KEY", ResponseKeyRef: "UNSET_RESPONSE_KEY"}, "sqlite:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer hook.Close()
	run, err := hook.bindings.OpenRun(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	id := server.Identity{Mode: server.ModePSK, PSKIdentity: "test-id"}
	identity, err := admissionIdentity("e", id)
	if err != nil {
		t.Fatal(err)
	}
	if err := hook.bindings.GrandfatherIdentities(context.Background(), "default", []string{identity}); err != nil {
		t.Fatal(err)
	}
	st := newAdmittingRegistrations(devices.Registrations(), hook)
	entered, release, finished := make(chan struct{}), make(chan struct{}), make(chan struct{})
	at := time.Now()
	go func() {
		defer close(finished)
		st.ProcessUplinkKeyed(&server.Registration{Endpoint: "e", Identity: id}, receiptPeer{id: id}, &server.Message{}, "send", at, func(string) error { close(entered); <-release; return errors.New("effect failed") })
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("effect did not start")
	}
	err = run.CloseRunIfNoPending(context.Background())
	close(release)
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("effect did not finish")
	}
	if !errors.Is(err, admission.ErrReceiptRunBusy) {
		t.Fatalf("close while effect in flight: %v", err)
	}
}
