package main

import (
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
)

func TestUplinkInterruptedEffectRestartAndConcurrentDuplicates(t *testing.T) {
	for _, operation := range []string{"send", "notify"} {
		t.Run(operation, func(t *testing.T) { testInterruptedEffectRestartAndConcurrentDuplicates(t, operation) })
	}
}

func testInterruptedEffectRestartAndConcurrentDuplicates(t *testing.T, operation string) {
	path := filepath.Join(t.TempDir(), "db")
	id := server.Identity{Mode: server.ModePSK, PSKIdentity: "test-id"}
	devices, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	devices.Registrations().Add(&server.Registration{ID: "r", Endpoint: "e", Identity: id})
	devices.Close()
	start := func() (*admittingRegistrations, func()) {
		devices, err := sqlite.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		hook, err := buildAdmissionHook(admissionSettings{URL: "https://example.com/v1/admission-decisions", Timeout: time.Second, RequestKeyRef: "UNSET_REQUEST_KEY", ResponseKeyRef: "UNSET_RESPONSE_KEY"}, "sqlite:"+path)
		if err != nil {
			t.Fatal(err)
		}
		openReceiptRunForTest(t, hook)
		return newAdmittingRegistrations(devices.Registrations(), hook), func() { hook.Close(); devices.Close() }
	}
	st, stop := start()
	reg, _ := st.ByID("r")
	mid := uint16(42)
	msg := &server.Message{MessageID: &mid}
	peer := receiptPeer{id: id}
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("expected interruption")
			}
		}()
		st.ProcessUplink(reg, peer, msg, operation, time.Now(), func() error { panic("crash before effect") })
	}()
	stop()
	st, stop = start()
	defer stop()
	reg, _ = st.ByID("r")
	var calls atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := st.ProcessUplink(reg, peer, msg, operation, time.Now(), func() error { calls.Add(1); return nil })
			if err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if got := calls.Load(); got != 1 {
		t.Fatalf("effects = %d, want 1", got)
	}
}
