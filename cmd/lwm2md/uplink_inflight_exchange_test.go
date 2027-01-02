package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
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
				putPSK(t, srv, "e", id)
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
				var cursor string
				var original time.Time
				var feed func(string) struct {
					Items []struct {
						Kind       string    `json:"kind"`
						AcceptedAt time.Time `json:"accepted_at"`
					} `json:"items"`
					Next string `json:"nextCursor"`
				}
				if operation == "send" && !fail {
					identity, err := admissionIdentity("e", id)
					if err != nil {
						t.Fatal(err)
					}
					if err := hook.bindings.GrandfatherIdentities(context.Background(), "default", []string{identity}); err != nil {
						t.Fatal(err)
					}
					addr := ""
					if peer.RemoteAddr() != nil {
						addr = peer.RemoteAddr().Network() + ":" + peer.RemoteAddr().String()
					}
					exchange := fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("%s/%s/%d", peer.Binding(), addr, mid))))
					original = time.Now().Add(-time.Second).UTC()
					if _, err := hook.bindings.RecordUplink(context.Background(), "default", identity, exchange, "send", original); err != nil {
						t.Fatal(err)
					}
					keys, err := apiv1.LoadKeys(strings.NewReader(fmt.Sprintf("key_test sha256:%x devices:read", sha256.Sum256([]byte("lwm_test_secret")))))
					if err != nil {
						t.Fatal(err)
					}
					h := apiv1.New(apiv1.Options{Keys: keys, UplinkReceipts: hook.bindings})
					feed = func(path string) (page struct {
						Items []struct {
							Kind       string    `json:"kind"`
							AcceptedAt time.Time `json:"accepted_at"`
						} `json:"items"`
						Next string `json:"nextCursor"`
					}) {
						req := httptest.NewRequest("GET", path, nil)
						req.Header.Set("Authorization", "Bearer lwm_test_secret")
						w := httptest.NewRecorder()
						h.ServeHTTP(w, req)
						if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &page) != nil {
							t.Fatalf("feed: %d %s", w.Code, w.Body.String())
						}
						return
					}
					p := feed("/v1/uplink-receipts")
					if len(p.Items) != 1 || p.Items[0].Kind != "existing_admission" || p.Next == "" {
						t.Fatalf("initial page: %+v", p)
					}
					cursor = p.Next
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
				initialWatermark := before.Add(-2 * time.Second)
				if err := devices.AdvanceUplinkWatermark(context.Background(), initialWatermark); err != nil {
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
				from := before.Add(-time.Second)
				if !original.IsZero() {
					from = original.Add(-time.Nanosecond)
				}
				query := fmt.Sprintf("/v1/uplink-receipt-coverage?from=%s&to=%s", from.UTC().Format(time.RFC3339Nano), watermark.Add(time.Nanosecond).UTC().Format(time.RFC3339Nano))
				checkCoverage := func(want string) {
					t.Helper()
					req := httptest.NewRequest("GET", query, nil)
					req.Header.Set("Authorization", "Bearer lwm_test_secret")
					w := httptest.NewRecorder()
					h.ServeHTTP(w, req)
					if w.Code != 200 || !strings.Contains(w.Body.String(), `"complete":`+want) || (want == "false" && !strings.Contains(w.Body.String(), `"reason":"watermark_not_reached"`)) {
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
				if cursor != "" {
					p := feed("/v1/uplink-receipts?cursor=" + cursor)
					if len(p.Items) != 1 || p.Items[0].Kind != "effect_completed" || !p.Items[0].AcceptedAt.Equal(original) {
						t.Fatalf("upgraded page: %+v, original %v", p, original)
					}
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
