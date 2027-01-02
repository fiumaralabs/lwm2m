package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/apiv1"
	"github.com/fiumaralabs/lwm2m/leshanapi"
	"github.com/fiumaralabs/lwm2m/link"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

func TestNotifyEventStoreFailureRetry(t *testing.T) {
	testNotifyPersistenceRetry(t, false)
}

// A state write failure is returned after the notification event is appended.
func TestNotifyPostAppendFailureRetry(t *testing.T) {
	testNotifyPersistenceRetry(t, true)
}

func TestNotifyPendingWriteFailureBeforeEffect(t *testing.T) {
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
	openReceiptRunForTest(t, hook)
	id := server.Identity{Mode: server.ModePSK, PSKIdentity: "test-id"}
	identity, err := admissionIdentity("e", id)
	if err != nil {
		t.Fatal(err)
	}
	if err := hook.bindings.GrandfatherIdentities(context.Background(), "default", []string{identity}); err != nil {
		t.Fatal(err)
	}
	st := newAdmittingRegistrations(devices.Registrations(), hook)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TRIGGER reject_pending BEFORE INSERT ON notify_pending_receipts BEGIN SELECT RAISE(FAIL, 'injected pending failure'); END`); err != nil {
		t.Fatal(err)
	}
	mid := uint16(42)
	ran := false
	_, err, outcome := st.ProcessUplinkKeyed(&server.Registration{Endpoint: "e", Identity: id}, receiptPeer{id: id}, &server.Message{MessageID: &mid}, "notify", time.Now(), func(string) error { ran = true; return nil })
	if ran || err == nil || outcome != "error" {
		t.Fatalf("effect=%v err=%v outcome=%q; want error before effect", ran, err, outcome)
	}
}

func TestNotifyDelayedRetryDoesNotExtendMIDLifetime(t *testing.T) {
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
	openReceiptRunForTest(t, hook)
	id := server.Identity{Mode: server.ModePSK, PSKIdentity: "test-id"}
	identity, err := admissionIdentity("e", id)
	if err != nil {
		t.Fatal(err)
	}
	if err := hook.bindings.GrandfatherIdentities(context.Background(), "default", []string{identity}); err != nil {
		t.Fatal(err)
	}
	st := newAdmittingRegistrations(devices.Registrations(), hook)
	reg := &server.Registration{Endpoint: "e", Identity: id}
	mid := uint16(42)
	msg := &server.Message{MessageID: &mid}
	at := time.Now()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, tc := range []struct {
		offset  time.Duration
		outcome string
		fail    bool
	}{
		{0, "error", true}, {200 * time.Second, "recorded", false}, {247 * time.Second, "recorded", false},
	} {
		attempt := at.Add(tc.offset)
		_, err, outcome := st.ProcessUplinkKeyed(reg, receiptPeer{id: id}, msg, "notify", attempt, func(key string) error {
			var highWater int64
			if err := db.QueryRow(`SELECT high_water_ns FROM admission_receipt_runs WHERE closed=0`).Scan(&highWater); err != nil {
				t.Fatal(err)
			}
			if highWater != attempt.UnixNano() {
				t.Errorf("AdvanceReceiptRun at %v: got %d want %d", tc.offset, highWater, attempt.UnixNano())
			}
			_, _, err := devices.Events().AppendKeyed("default", "lwm2m.notification", "e", key, json.RawMessage(`{}`))
			if err != nil {
				return err
			}
			if tc.fail {
				return fmt.Errorf("injected post-append failure")
			}
			return nil
		})
		if err != nil || outcome != tc.outcome {
			t.Fatalf("at %v: outcome %q want %q err %v", tc.offset, outcome, tc.outcome, err)
		}
		if tc.offset == 200*time.Second {
			var accepted int64
			if err := db.QueryRow(`SELECT accepted_at FROM admission_uplink_receipts WHERE kind='effect_completed'`).Scan(&accepted); err != nil {
				t.Fatal(err)
			}
			if accepted != attempt.UnixNano() {
				t.Errorf("completed accepted_at at %v: got %d want %d", tc.offset, accepted, attempt.UnixNano())
			}
		}
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM events WHERE type='lwm2m.notification'`).Scan(&n); err != nil || n != 2 {
		t.Fatalf("events=%d, want 2: %v", n, err)
	}
}

func TestNotifyMIDReuseAfterExpiry(t *testing.T) {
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
	openReceiptRunForTest(t, hook)
	id := server.Identity{Mode: server.ModePSK, PSKIdentity: "test-id"}
	identity, err := admissionIdentity("e", id)
	if err != nil {
		t.Fatal(err)
	}
	if err := hook.bindings.GrandfatherIdentities(context.Background(), "default", []string{identity}); err != nil {
		t.Fatal(err)
	}
	st := newAdmittingRegistrations(devices.Registrations(), hook)
	reg := &server.Registration{Endpoint: "e", Identity: id}
	mid := uint16(42)
	msg := &server.Message{MessageID: &mid}
	at := time.Now()
	for _, tc := range []struct {
		offset  time.Duration
		outcome string
	}{{0, "recorded"}, {246 * time.Second, "duplicate"}, {247 * time.Second, "recorded"}} {
		_, err, outcome := st.ProcessUplinkKeyed(reg, receiptPeer{id: id}, msg, "notify", at.Add(tc.offset), func(key string) error {
			_, _, err := devices.Events().AppendKeyed("default", "lwm2m.notification", "e", key, json.RawMessage(`{}`))
			return err
		})
		if err != nil || outcome != tc.outcome {
			t.Fatalf("at %v: outcome %q err %v", tc.offset, outcome, err)
		}
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM events WHERE type='lwm2m.notification'`).Scan(&n); err != nil || n != 2 {
		t.Fatalf("events=%d, want 2: %v", n, err)
	}
}

func TestNotifyPostAppendFailureRetryAcrossRestart(t *testing.T) {
	if os.Getenv("LWM_NOTIFY_PHASE") != "" {
		testNotifyPersistenceRetry(t, true)
		return
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "db")
	marker := filepath.Join(dir, "ready")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	child := func(phase string) *exec.Cmd {
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestNotifyPostAppendFailureRetryAcrossRestart$", "-test.v")
		cmd.Env = append(os.Environ(), "LWM_NOTIFY_PHASE="+phase, "LWM_NOTIFY_DB="+path, "LWM_NOTIFY_MARKER="+marker)
		return cmd
	}
	first := child("first")
	if err := first.Start(); err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(marker); err == nil {
			break
		}
		select {
		case <-ctx.Done():
			first.Process.Kill()
			first.Wait()
			t.Fatal("first daemon did not reach failed effect")
		case <-time.After(10 * time.Millisecond):
		}
	}
	if err := first.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	first.Wait()
	out, err := child("second").CombinedOutput()
	if err != nil {
		t.Fatalf("restart retry failed: %v\n%s", err, out)
	}
}

func testNotifyPersistenceRetry(t *testing.T, failState bool) {
	t.Helper()
	phase := os.Getenv("LWM_NOTIFY_PHASE")
	path := os.Getenv("LWM_NOTIFY_DB")
	if path == "" {
		path = filepath.Join(t.TempDir(), "db")
	}
	devices, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer devices.Close()
	id := server.Identity{Mode: server.ModePSK, PSKIdentity: "test-id"}
	if phase != "second" {
		devices.Registrations().Add(&server.Registration{ID: "r", Endpoint: "e", Version: "1.1", Identity: id, LastUpdate: time.Now(), Lifetime: time.Hour, Objects: []link.Object{{ID: 3}}})
	}
	hook, err := buildAdmissionHook(admissionSettings{URL: "https://example.com/v1/admission-decisions", Timeout: time.Second, RequestKeyRef: "UNSET_REQUEST_KEY", ResponseKeyRef: "UNSET_RESPONSE_KEY"}, "sqlite:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer hook.Close()
	openReceiptRunForTest(t, hook)
	const token = "lwm_test_notify_synthetic"
	keys, err := apiv1.LoadKeys(strings.NewReader(fmt.Sprintf("key_test sha256:%x admin", sha256.Sum256([]byte(token)))))
	if err != nil {
		t.Fatal(err)
	}
	srv, native, executor, dispatcher := newDaemonWithAdmission(server.Config{}, leshanapi.New(leshanapi.Options{}), keys, false, apiv1.NewMemoryBootstrapSessionStore(), nil, hook, devices)
	putPSK(t, srv, "e", id)
	defer srv.Close()
	defer executor.Close()
	defer dispatcher.Close()
	peer := &observeRecoveryPeer{receiptPeer: receiptPeer{id: id}}
	resp, after := srv.HandleUplink(peer, &server.Message{Code: codes.POST, Path: "/rd/r", Query: []string{"lt=3600"}})
	if after != nil {
		after()
	}
	if resp.Code != codes.Changed {
		t.Fatalf("update %v", resp.Code)
	}
	api := httptest.NewServer(native)
	defer api.Close()
	request := func(method, path, body string, status int) []byte {
		t.Helper()
		req, err := http.NewRequest(method, api.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		r, err := api.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		b, err := io.ReadAll(r.Body)
		if err != nil || r.StatusCode != status {
			t.Fatalf("%s %s: %d %s %v", method, path, r.StatusCode, b, err)
		}
		return b
	}
	if phase != "second" {
		request("POST", "/v1/devices", `{"endpoint":"e"}`, 201)
	}
	var ob store.Observation
	if err := json.Unmarshal(request("POST", "/v1/devices/e/observations", `{"paths":["/3/0/0"]}`, 201), &ob); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for {
		if err := json.Unmarshal(request("GET", "/v1/observations/"+ob.ID, "", 200), &ob); err != nil {
			t.Fatal(err)
		}
		if ob.Status == "active" {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatalf("observation not active: %+v", ob)
		case <-time.After(10 * time.Millisecond):
		}
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.Exec("PRAGMA busy_timeout=5000"); err != nil {
		t.Fatal(err)
	}
	trigger := `CREATE TRIGGER fail_notify BEFORE INSERT ON events WHEN NEW.type = 'lwm2m.notification' BEGIN SELECT RAISE(FAIL, 'injected'); END`
	if failState {
		trigger = `CREATE TRIGGER fail_notify BEFORE INSERT ON state_values BEGIN SELECT RAISE(FAIL, 'injected'); END`
	}
	if phase != "second" {
		if _, err := db.Exec(trigger); err != nil {
			t.Fatal(err)
		}
	}
	cf := lwm2m.FormatText
	mid := uint16(42)
	seq := uint32(1)
	msg := &server.Message{Code: codes.Content, Token: peer.token, MessageID: &mid, Observe: &seq, Format: &cf, Payload: []byte("value")}
	count := func(query string) int {
		t.Helper()
		var n int
		if err := db.QueryRow(query).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	var outcomes []string
	srv.SetUplinkCompletionHookForTest(func(c server.UplinkCompletion) { outcomes = append(outcomes, c.Outcome) })
	defer srv.SetUplinkCompletionHookForTest(nil)
	if phase != "second" {
		if err := srv.AcceptNotification(peer, msg); err == nil {
			t.Fatal("a notification that was not stored was accepted")
		}
		if len(outcomes) != 1 || outcomes[0] != "error" {
			t.Fatalf("failed outcome: %v", outcomes)
		}
		if n := count(`SELECT count(*) FROM admission_uplink_receipts WHERE operation='notify'`); n != 0 {
			t.Fatalf("failed effect committed %d receipts; outcomes=%v", n, outcomes)
		}
		if err := json.Unmarshal(request("GET", "/v1/observations/"+ob.ID, "", 200), &ob); err != nil {
			t.Fatal(err)
		}
		if ob.NotificationCount != 1 {
			t.Fatalf("count after failed event persistence=%d, want 1", ob.NotificationCount)
		}
		if failState {
			if n := count(`SELECT count(*) FROM events WHERE type='lwm2m.notification'`); n != 1 {
				t.Fatalf("events after first attempt=%d, want 1", n)
			}
		}
		if phase == "first" {
			if err := os.WriteFile(os.Getenv("LWM_NOTIFY_MARKER"), []byte("ready"), 0600); err != nil {
				t.Fatal(err)
			}
			for {
				time.Sleep(time.Second)
			}
		}
	}
	if _, err := db.Exec(`DROP TRIGGER fail_notify`); err != nil {
		t.Fatal(err)
	}
	if err := srv.AcceptNotification(peer, msg); err != nil {
		t.Fatal(err)
	}
	if n := count(`SELECT count(*) FROM events WHERE type='lwm2m.notification'`); n != 1 {
		t.Fatalf("events after retry=%d, want 1; outcomes=%v", n, outcomes)
	}
	if n := count(`SELECT count(*) FROM admission_uplink_receipts WHERE operation='notify'`); n != 1 {
		t.Fatalf("retry committed %d receipts; outcomes=%v", n, outcomes)
	}
	if err := json.Unmarshal(request("GET", "/v1/observations/"+ob.ID, "", 200), &ob); err != nil {
		t.Fatal(err)
	}
	// A recreated observation starts its delivery count afresh.
	wantCount := uint64(2)
	if phase == "second" {
		wantCount = 1
	}
	if ob.NotificationCount != wantCount {
		t.Fatalf("count after retry=%d, want %d", ob.NotificationCount, wantCount)
	}
	seq++ // Newer sequence reaches the receipt recorder with the same MID.
	if err := srv.AcceptNotification(peer, msg); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(request("GET", "/v1/observations/"+ob.ID, "", 200), &ob); err != nil {
		t.Fatal(err)
	}
	if ob.NotificationCount != wantCount {
		t.Fatalf("count after duplicate=%d, want %d", ob.NotificationCount, wantCount)
	}
	if n := count(`SELECT count(*) FROM events WHERE type='lwm2m.notification'`); n != 1 {
		t.Fatalf("events=%d outcomes=%v", n, outcomes)
	}
	if n := count(`SELECT count(*) FROM admission_uplink_receipts WHERE operation='notify'`); n != 1 {
		t.Fatalf("receipts=%d outcomes=%v", n, outcomes)
	}
	if phase == "second" {
		if len(outcomes) != 2 || outcomes[0] != "recorded" || outcomes[1] != "duplicate" {
			t.Fatalf("restart outcomes=%v", outcomes)
		}
	} else if len(outcomes) != 3 || outcomes[1] != "recorded" || outcomes[2] != "duplicate" {
		t.Fatalf("attempts/outcomes=%v", outcomes)
	}
}
