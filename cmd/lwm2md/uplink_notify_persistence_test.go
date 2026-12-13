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

func TestNotifyPostAppendFailureRetryAcrossRestart(t *testing.T) {
	testNotifyPersistenceRetry(t, true, true)
}

func testNotifyPersistenceRetry(t *testing.T, failState bool, restart ...bool) {
	t.Helper()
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
	const token = "lwm_test_notify_synthetic"
	keys, err := apiv1.LoadKeys(strings.NewReader(fmt.Sprintf("key_test sha256:%x admin", sha256.Sum256([]byte(token)))))
	if err != nil {
		t.Fatal(err)
	}
	srv, native, executor, dispatcher := newDaemonWithAdmission(server.Config{}, leshanapi.New(leshanapi.Options{}), keys, false, apiv1.NewMemoryBootstrapSessionStore(), nil, hook, devices)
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
	request("POST", "/v1/devices", `{"endpoint":"e"}`, 201)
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
	if _, err := db.Exec(trigger); err != nil {
		t.Fatal(err)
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
	if err := srv.AcceptNotification(peer, msg); err != nil {
		t.Fatalf("publish effect failure gap: %v", err)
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
	if _, err := db.Exec(`DROP TRIGGER fail_notify`); err != nil {
		t.Fatal(err)
	}
	if len(restart) > 0 && restart[0] {
		api.Close()
		srv.Close()
		executor.Close()
		dispatcher.Close()
		hook.Close()
		devices.Close()
		devices, err = sqlite.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer devices.Close()
		hook, err = buildAdmissionHook(admissionSettings{URL: "https://example.com/v1/admission-decisions", Timeout: time.Second, RequestKeyRef: "UNSET_REQUEST_KEY", ResponseKeyRef: "UNSET_RESPONSE_KEY"}, "sqlite:"+path)
		if err != nil {
			t.Fatal(err)
		}
		defer hook.Close()
		openReceiptRunForTest(t, hook)
		srv, native, executor, dispatcher = newDaemonWithAdmission(server.Config{}, leshanapi.New(leshanapi.Options{}), keys, false, apiv1.NewMemoryBootstrapSessionStore(), nil, hook, devices)
		defer srv.Close()
		defer executor.Close()
		defer dispatcher.Close()
		srv.SetUplinkCompletionHookForTest(func(c server.UplinkCompletion) { outcomes = append(outcomes, c.Outcome) })
		peer = &observeRecoveryPeer{receiptPeer: receiptPeer{id: id}}
		resp, after = srv.HandleUplink(peer, &server.Message{Code: codes.POST, Path: "/rd/r", Query: []string{"lt=3600"}})
		if after != nil {
			after()
		}
		if resp.Code != codes.Changed {
			t.Fatalf("restart update %v", resp.Code)
		}
		api = httptest.NewServer(native)
		defer api.Close()
		if err := json.Unmarshal(request("POST", "/v1/devices/e/observations", `{"paths":["/3/0/0"]}`, 201), &ob); err != nil {
			t.Fatal(err)
		}
		for {
			if err := json.Unmarshal(request("GET", "/v1/observations/"+ob.ID, "", 200), &ob); err != nil {
				t.Fatal(err)
			}
			if ob.Status == "active" {
				break
			}
			select {
			case <-ctx.Done():
				t.Fatal("restart observation not active")
			case <-time.After(10 * time.Millisecond):
			}
		}
		msg.Token = peer.token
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
	// Effects are at-least-once across stores: the retry repeats the prior count.
	if ob.NotificationCount != 2 {
		t.Fatalf("count after retry=%d, want 2", ob.NotificationCount)
	}
	seq++ // Newer sequence reaches the receipt recorder with the same MID.
	if err := srv.AcceptNotification(peer, msg); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(request("GET", "/v1/observations/"+ob.ID, "", 200), &ob); err != nil {
		t.Fatal(err)
	}
	if ob.NotificationCount != 2 {
		t.Fatalf("count after duplicate=%d, want 2", ob.NotificationCount)
	}
	if n := count(`SELECT count(*) FROM events WHERE type='lwm2m.notification'`); n != 1 {
		t.Fatalf("events=%d outcomes=%v", n, outcomes)
	}
	if n := count(`SELECT count(*) FROM admission_uplink_receipts WHERE operation='notify'`); n != 1 {
		t.Fatalf("receipts=%d outcomes=%v", n, outcomes)
	}
	if len(outcomes) != 3 || outcomes[1] != "recorded" || outcomes[2] != "duplicate" {
		t.Fatalf("attempts/outcomes=%v", outcomes)
	}
}
