package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/apiv1"
	"github.com/fiumaralabs/lwm2m/link"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

func TestUplinkWatermarkAtDaemonExchangeLock(t *testing.T) {
	for _, operation := range []string{"send", "notify"} {
		for _, fail := range []bool{false, true} {
			name := operation
			if fail {
				name += "/failure"
			} else {
				name += "/success"
			}
			t.Run(name, func(t *testing.T) {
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
				defer hook.Close()
				openReceiptRunForTest(t, hook)
				st := newAdmittingRegistrations(devices.Registrations(), hook)
				srv := server.New(server.Config{Store: st})
				defer srv.Close()
				outcomes := make(chan string, 1)
				srv.SetUplinkCompletionHookForTest(func(c server.UplinkCompletion) { outcomes <- c.Outcome })
				defer srv.SetUplinkCompletionHookForTest(nil)
				peer := &observeRecoveryPeer{receiptPeer: receiptPeer{id: id}}
				resp, after := srv.HandleUplink(peer, &server.Message{Code: codes.POST, Path: "/rd/r", Query: []string{"lt=3600"}})
				if after != nil {
					after()
				}
				if resp.Code != codes.Changed {
					t.Fatalf("update: %v", resp.Code)
				}
				if operation == "notify" {
					_, response, err := srv.Observe(context.Background(), "e", lwm2m.MustParsePath("/3/0/0"), server.ObserveOptions{})
					if err != nil || !response.Success() {
						t.Fatalf("observe: %v %v", response, err)
					}
				}
				mid := uint16(42)
				cf := lwm2m.FormatSenMLJSON
				msg := &server.Message{Code: codes.POST, Path: "/dp", Format: &cf, MessageID: &mid, Payload: []byte(`[{"n":"/3/0/0","vs":"value"}]`)}
				if operation == "notify" {
					cf = lwm2m.FormatText
					seq := uint32(1)
					msg = &server.Message{Code: codes.Content, Token: peer.token, MessageID: &mid, Observe: &seq, Format: &cf, Payload: []byte("value")}
				}
				// Hold the real daemon lock stripe, not a recorder replacement.
				for i := range st.uplinkLocks {
					st.uplinkLocks[i].Lock()
				}
				released := false
				defer func() {
					if !released {
						for i := range st.uplinkLocks {
							st.uplinkLocks[i].Unlock()
						}
					}
				}()
				before := time.Now()
				if err := devices.AdvanceUplinkWatermark(context.Background(), before.Add(-time.Second)); err != nil {
					t.Fatal(err)
				}
				done := make(chan struct{})
				go func() {
					defer close(done)
					if operation == "send" {
						_, after := srv.HandleUplink(peer, msg)
						if after != nil {
							after()
						}
					} else {
						_ = srv.AcceptNotification(peer, msg)
					}
				}()
				deadline := time.Now().Add(3 * time.Second)
				for {
					buf := make([]byte, 1<<20)
					n := runtime.Stack(buf, true)
					blocked := false
					for _, stack := range strings.Split(string(buf[:n]), "\n\n") {
						if strings.Contains(stack, "ProcessUplinkKeyed") && strings.Contains(stack, "[select]") {
							blocked = true
							break
						}
					}
					if blocked {
						break
					}
					if time.Now().After(deadline) {
						t.Fatal("uplink did not reach daemon exchange lock")
					}
					time.Sleep(time.Millisecond)
				}
				watermark := srv.LowWatermark()
				if err := devices.AdvanceUplinkWatermark(context.Background(), watermark); err != nil {
					t.Fatal(err)
				}
				keys, err := apiv1.LoadKeys(strings.NewReader(fmt.Sprintf("key_test sha256:%x devices:read", sha256.Sum256([]byte("lwm_test_secret")))))
				if err != nil {
					t.Fatal(err)
				}
				h := apiv1.New(apiv1.Options{Keys: keys, UplinkReceipts: hook.bindings, UplinkWatermark: devices, Server: srv})
				// Simulate a watermark already persisted beyond this handler's
				// possible upgrade time, as can happen before a retransmit.
				if err := devices.AdvanceUplinkWatermark(context.Background(), watermark.Add(248*time.Second)); err != nil {
					t.Fatal(err)
				}
				query := fmt.Sprintf("/v1/uplink-receipt-coverage?from=%s&to=%s", before.Add(-time.Second).UTC().Format(time.RFC3339Nano), watermark.Add(time.Nanosecond).UTC().Format(time.RFC3339Nano))
				checkCoverage := func(want string) {
					t.Helper()
					req := httptest.NewRequest("GET", query, nil)
					req.Header.Set("Authorization", "Bearer lwm_test_secret")
					w := httptest.NewRecorder()
					h.ServeHTTP(w, req)
					if w.Code != 200 || !strings.Contains(w.Body.String(), `"complete":`+want) {
						t.Fatalf("coverage: %d %s", w.Code, w.Body.String())
					}
				}
				checkCoverage("false")
				if watermark.Before(before) || watermark.After(time.Now()) {
					t.Fatalf("invalid in-flight watermark %v", watermark)
				}
				time.Sleep(2 * time.Millisecond)
				if got := srv.LowWatermark(); !got.Equal(watermark) {
					t.Errorf("watermark advanced while exchange locked: %v -> %v", watermark, got)
				}
				if fail {
					hook.Close()
				}
				for i := range st.uplinkLocks {
					st.uplinkLocks[i].Unlock()
				}
				released = true
				select {
				case <-done:
				case <-time.After(5 * time.Second):
					t.Fatal("uplink did not finish")
				}
				want := "recorded"
				if fail {
					want = "error"
				}
				if got := <-outcomes; got != want {
					t.Errorf("outcome = %q, want %q", got, want)
				}
				if got := srv.LowWatermark(); !got.After(watermark) {
					t.Errorf("watermark did not advance: %v -> %v", watermark, got)
				}
				if !fail {
					// The persisted watermark must also pass the dedup lifetime.
					if err := devices.AdvanceUplinkWatermark(context.Background(), watermark.Add(248*time.Second)); err != nil {
						t.Fatal(err)
					}
					checkCoverage("true")
				}
			})
		}
	}
}
