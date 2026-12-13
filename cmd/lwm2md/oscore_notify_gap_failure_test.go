package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/apiv1"
	"github.com/fiumaralabs/lwm2m/leshanapi"
	"github.com/fiumaralabs/lwm2m/security/oscore"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/fiumaralabs/lwm2m/transport/coap"
)

func TestOSCORENotifyGapWriteFailureRetransmission(t *testing.T) {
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
	id, err := admissionIdentity("pump", server.Identity{Mode: server.ModeOSCORE, OSCORESenderID: []byte{2}, OSCOREEndpoint: "pump"})
	if err != nil {
		t.Fatal(err)
	}
	if err := hook.bindings.GrandfatherIdentities(context.Background(), "default", []string{id}); err != nil {
		t.Fatal(err)
	}
	hook.admitted.Store(id, struct{}{})
	const token = "lwm_test_gap_synthetic"
	keys, err := apiv1.LoadKeys(strings.NewReader(fmt.Sprintf("key_test sha256:%x admin", sha256.Sum256([]byte(token)))))
	if err != nil {
		t.Fatal(err)
	}
	srv, api, executor, dispatcher := newDaemonWithAdmission(server.Config{}, leshanapi.New(leshanapi.Options{}), keys, true, apiv1.NewMemoryBootstrapSessionStore(), nil, hook, devices)
	defer srv.Close()
	defer executor.Close()
	defer dispatcher.Close()
	b := coap.New(srv)
	defer b.Close()
	params := oscore.Params{MasterSecret: []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}, SenderID: []byte{2}, RecipientID: []byte{1}}
	if err := b.EnableOSCORE().Put("pump", params.Reverse()); err != nil {
		t.Fatal(err)
	}
	addr, err := b.ListenUDP("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	osc, err := oscore.New(params)
	if err != nil {
		t.Fatal(err)
	}
	c := testclient.NewOSCORE(testclient.Config{Endpoint: "pump", DisableBlockwise: true}, osc)
	defer c.Close()
	p := lwm2m.MustParsePath("/3/0/9")
	c.Set(p, lwm2m.Integer(99))
	if err := c.Dial(addr.String()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	r, err := c.Register(ctx)
	if err != nil || r.Code != 65 {
		t.Fatalf("register: %+v %v", r, err)
	}
	request := func(method, path, body string, status int) []byte {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		api.ServeHTTP(w, req)
		if w.Code != status {
			t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body.String())
		}
		return w.Body.Bytes()
	}
	request("POST", "/v1/devices", `{"endpoint":"pump"}`, 201)
	var ob store.Observation
	if err := json.Unmarshal(request("POST", "/v1/devices/pump/observations", `{"paths":["/3/0/9"]}`, 201), &ob); err != nil {
		t.Fatal(err)
	}
	for ob.Status != "active" {
		select {
		case <-ctx.Done():
			t.Fatal("observation not active")
		case <-time.After(10 * time.Millisecond):
		}
		if err := json.Unmarshal(request("GET", "/v1/observations/"+ob.ID, "", 200), &ob); err != nil {
			t.Fatal(err)
		}
	}
	req, ok := c.LastRequest()
	if !ok || req.Observe == nil {
		t.Fatal("missing observe")
	}
	db, err := sql.Open("sqlite", sqliteTestDSN(path))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	// Force the lookup branch into the real MarkPendingReceiptGap. The trigger
	// fails its actual high-water UPDATE, after the pending gap is published.
	for _, q := range []string{`ALTER TABLE admission_uplink_receipts RENAME TO hidden_uplink_receipts`, `CREATE TRIGGER fail_gap_highwater BEFORE UPDATE ON admission_receipt_runs BEGIN SELECT RAISE(FAIL, 'injected gap high-water failure'); END`} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	completed := make(chan server.UplinkCompletion, 4)
	srv.SetUplinkCompletionHookForTest(func(e server.UplinkCompletion) { completed <- e })
	defer srv.SetUplinkCompletionHookForTest(nil)
	done := make(chan error, 1)
	go func() { done <- c.Notify(ctx, req.Token) }()
	var failed server.UplinkCompletion
	select {
	case failed = <-completed:
		if failed.Outcome != "error" || failed.MessageID == nil || !hook.bindings.HasPendingReceiptGaps() {
			t.Fatalf("failed gap write completion: %+v", failed)
		}
	case err := <-done:
		t.Fatalf("ACK before gap failure: %v", err)
	case <-ctx.Done():
		t.Fatal("gap failure not processed")
	}
	// Allow any erroneous ACK to arrive while the storage failure remains active.
	select {
	case err := <-done:
		t.Fatalf("ACK after failed high-water write: %v", err)
	case <-time.After(150 * time.Millisecond):
	}
	for _, q := range []string{`DROP TRIGGER fail_gap_highwater`, `ALTER TABLE hidden_uplink_receipts RENAME TO admission_uplink_receipts`} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	select {
	case accepted := <-completed:
		if accepted.Outcome != "recorded" || accepted.MessageID == nil || *accepted.MessageID != *failed.MessageID {
			t.Fatalf("retransmission completion: failed=%+v accepted=%+v", failed, accepted)
		}
	case <-ctx.Done():
		t.Fatal("retransmission not processed")
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("retransmission not ACKed")
	}
	events, _, err := devices.Events().List("default", store.EventFilter{Type: "lwm2m.notification", Device: "pump", Limit: 10})
	if err != nil || len(events) != 1 {
		t.Fatalf("events=%v err=%v, want one", events, err)
	}
	if _, ok := srv.Store().ByEndpoint("pump"); !ok {
		t.Fatal("device deregistered")
	}
}
