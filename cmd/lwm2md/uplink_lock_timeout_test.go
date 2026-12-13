package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/admission"
	"github.com/fiumaralabs/lwm2m/apiv1"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store/memory"
)

func TestUplinkLockTimeoutPublishesGap(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	hook, err := buildAdmissionHook(admissionSettings{URL: "https://example.com/v1/admission-decisions", Timeout: time.Second, RequestKeyRef: "UNSET_REQUEST_KEY", ResponseKeyRef: "UNSET_RESPONSE_KEY"}, "sqlite:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer hook.Close()
	if _, err := hook.bindings.OpenRun(context.Background()); err != nil {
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
	// Future timestamps exercise durable high-water advancement too, while the
	// earlier point still precedes this run's start.
	at := time.Now().UTC().Add(30 * time.Second)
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
	wm := &memory.UplinkWatermark{}
	if err := wm.AdvanceUplinkWatermark(context.Background(), at.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := wm.AdvanceUplinkWatermark(context.Background(), at.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	srv := server.New(server.Config{})
	defer srv.Close()
	keys, err := apiv1.LoadKeys(strings.NewReader(fmt.Sprintf("key_test sha256:%x devices:read", sha256.Sum256([]byte("lwm_test_secret")))))
	if err != nil {
		t.Fatal(err)
	}
	h := apiv1.New(apiv1.Options{Keys: keys, UplinkReceipts: hook.bindings, UplinkWatermark: wm, Server: srv})
	pathQuery := fmt.Sprintf("/v1/uplink-receipt-coverage?from=%s&to=%s", at.Add(-time.Second).Format(time.RFC3339Nano), at.Add(time.Second).Format(time.RFC3339Nano))
	req := httptest.NewRequest("GET", pathQuery, nil)
	req.Header.Set("Authorization", "Bearer lwm_test_secret")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"complete":false`) || !strings.Contains(w.Body.String(), `"reason":"receipt_gap"`) {
		t.Fatalf("coverage after timeout: %d %s", w.Code, w.Body.String())
	}
	// Simulate a crash: close the database without closing the active run.
	if err := hook.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := admission.OpenSQLiteBindingStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if _, err := reopened.OpenRun(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, point := range []time.Time{at.Add(-time.Minute), at} {
		gaps, err = reopened.ReceiptGaps(context.Background(), "default", point, point)
		if err != nil || len(gaps) == 0 {
			t.Fatalf("missing timeout gap at %s after restart: %v %v", point, gaps, err)
		}
	}
}
