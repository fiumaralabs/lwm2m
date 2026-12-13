package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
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
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/fiumaralabs/lwm2m/transport/coap"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

func TestAdmissionSendDTLSStoresValueAndEvent(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		t.Run(fmt.Sprintf("history=%t", enabled), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "devices.db")
			devices, err := sqlite.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer devices.Close()
			now := time.Now()
			devices.Registrations().Add(&server.Registration{ID: "restored", Endpoint: "sender", Version: "1.1", Lifetime: time.Hour, LastUpdate: now, RegisteredAt: now, Identity: server.Identity{Mode: server.ModePSK, PSKIdentity: "sender-id"}})
			hook, err := buildAdmissionHook(admissionSettings{URL: "https://example.com/v1/admission-decisions", Timeout: time.Second, RequestKeyRef: "UNSET_REQUEST_KEY", ResponseKeyRef: "UNSET_RESPONSE_KEY"}, "sqlite:"+path)
			if err != nil {
				t.Fatal(err)
			}
			defer hook.Close()
			openReceiptRunForTest(t, hook)
			const apiToken = "lwm_test_admission_synthetic"
			keys, err := apiv1.LoadKeys(strings.NewReader(fmt.Sprintf("key_test sha256:%x admin", sha256.Sum256([]byte(apiToken)))))
			if err != nil {
				t.Fatal(err)
			}
			srv, native, executor, dispatcher := newDaemonWithAdmission(server.Config{}, leshanapi.New(leshanapi.Options{}), keys, enabled, apiv1.NewMemoryBootstrapSessionStore(), nil, hook, devices)
			defer srv.Close()
			defer executor.Close()
			defer dispatcher.Close()
			key := []byte("0123456789abcdef")
			if err := srv.Security().Put(server.SecurityInfo{Endpoint: "sender", PSKIdentity: "sender-id", PSKKey: key}); err != nil {
				t.Fatal(err)
			}
			cb := coap.New(srv)
			defer cb.Close()
			addr, err := cb.ListenDTLS("127.0.0.1:0", coap.DTLSConfig{})
			if err != nil {
				t.Fatal(err)
			}
			c := testclient.New(testclient.Config{Endpoint: "sender", DisableBlockwise: true})
			defer c.Close()
			p := lwm2m.MustParsePath("/3303/0/5700")
			c.Set(p, lwm2m.Float(19.5))
			notifyPath := lwm2m.MustParsePath("/3/0/0")
			c.Set(notifyPath, lwm2m.String("initial"))
			if err := c.DialDTLS(addr.String(), testclient.PSKConfig("sender-id", key)...); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if res, err := c.Register(ctx); err != nil || res.Code != codes.Created {
				t.Fatalf("register: %+v %v", res, err)
			}
			nodes := []lwm2m.Node{{Path: p, Kind: lwm2m.KindValue, Value: lwm2m.Float(19.5)}}
			if res, err := c.Send(ctx, nodes, lwm2m.FormatSenMLCBOR); err != nil || res.Code != codes.Changed {
				t.Fatalf("send: %+v %v", res, err)
			}
			// Check real daemon wiring, not just the recorder interface.
			db, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			db.SetMaxOpenConns(1)
			if _, err := db.Exec("PRAGMA busy_timeout=5000"); err != nil {
				t.Fatal(err)
			}
			countReceipts := func(operation string) int {
				t.Helper()
				var n int
				if err := db.QueryRow(`SELECT count(*) FROM admission_uplink_receipts WHERE tenant_id='default' AND operation=?`, operation).Scan(&n); err != nil {
					t.Fatal(err)
				}
				return n
			}
			if n := countReceipts("send"); n != 1 {
				t.Fatalf("accepted Send receipts = %d, want 1", n)
			}
			for {
				events, _, err := devices.Events().List("default", store.EventFilter{Type: "lwm2m.send", Device: "sender", Limit: 10})
				if err != nil {
					t.Fatal(err)
				}
				values, err := devices.State().List("default", "sender", "", nil)
				if err != nil {
					t.Fatal(err)
				}
				if len(events) == 1 && len(values) == 1 {
					var payload struct {
						Format string `json:"format"`
					}
					if err := json.Unmarshal(events[0].Data, &payload); err != nil || payload.Format != "senml-cbor" {
						t.Fatalf("send event payload=%s err=%v", events[0].Data, err)
					}
					if values[0].Path != p.String() || string(values[0].Value) != "19.5" || values[0].Source != "send" {
						t.Fatalf("values = %+v", values)
					}
					break
				}
				select {
				case <-ctx.Done():
					t.Fatalf("missing send effects: events=%+v values=%+v", events, values)
				case <-time.After(10 * time.Millisecond):
				}
			}
			points, err := devices.TimeSeries().Query("default", "sender", p.String(), now.Add(-time.Hour), time.Now().Add(time.Hour))
			if err != nil || (enabled && (len(points) != 1 || points[0].V != 19.5)) || (!enabled && len(points) != 0) {
				t.Fatalf("send history = %+v, error %v", points, err)
			}
			boolPath := lwm2m.MustParsePath("/3303/0/5701")
			stamp := time.Unix(1700000000, 0).UTC()
			boolNode := lwm2m.Node{Path: boolPath, Kind: lwm2m.KindValue, Value: lwm2m.Boolean(true), HasTime: true, Time: float64(stamp.Unix())}
			if res, err := c.Send(ctx, []lwm2m.Node{boolNode}, lwm2m.FormatSenMLCBOR); err != nil || res.Code != codes.Changed {
				t.Fatalf("timestamped send: %+v %v", res, err)
			}
			for {
				points, err := devices.TimeSeries().Query("default", "sender", boolPath.String(), stamp.Add(-time.Hour), stamp.Add(time.Hour))
				if err != nil {
					t.Fatal(err)
				}
				if !enabled && len(points) == 0 {
					break
				}
				if enabled && len(points) == 1 {
					if points[0].V != true || !points[0].T.Equal(stamp) {
						t.Fatalf("timestamped send history = %+v", points)
					}
					break
				}
				select {
				case <-ctx.Done():
					t.Fatalf("missing timestamped send history: %+v", points)
				case <-time.After(10 * time.Millisecond):
				}
			}
			received := make(chan struct{}, 10)
			receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				received <- struct{}{}
				w.WriteHeader(http.StatusNoContent)
			}))
			defer receiver.Close()
			api := httptest.NewServer(native)
			defer api.Close()
			request := func(method, path, body string, status int) []byte {
				t.Helper()
				req, err := http.NewRequest(method, api.URL+path, strings.NewReader(body))
				if err != nil {
					t.Fatal(err)
				}
				req.Header.Set("Authorization", "Bearer "+apiToken)
				req.Header.Set("Content-Type", "application/json")
				res, err := api.Client().Do(req)
				if err != nil {
					t.Fatal(err)
				}
				defer res.Body.Close()
				b, _ := io.ReadAll(res.Body)
				if res.StatusCode != status {
					t.Fatalf("%s %s: %d %s", method, path, res.StatusCode, b)
				}
				return b
			}
			request("POST", "/v1/devices", `{"endpoint":"sender"}`, 201)
			request("POST", "/v1/webhooks", fmt.Sprintf(`{"url":%q,"types":["lwm2m.notification"],"status":"active"}`, receiver.URL), 201)
			if err := dispatcher.Start(context.Background()); err != nil {
				t.Fatal(err)
			}
			var observation store.Observation
			if err := json.Unmarshal(request("POST", "/v1/devices/sender/observations", `{"paths":["/3/0/0"]}`, 201), &observation); err != nil {
				t.Fatal(err)
			}
			for {
				if err := json.Unmarshal(request("GET", "/v1/observations/"+observation.ID, "", 200), &observation); err != nil {
					t.Fatal(err)
				}
				if observation.Status == "active" {
					break
				}
				select {
				case <-ctx.Done():
					t.Fatalf("observation not active: %+v", observation)
				case <-time.After(10 * time.Millisecond):
				}
			}
			req, ok := c.LastRequest()
			if !ok || req.Observe == nil {
				t.Fatalf("missing observe request: %+v", req)
			}
			// Simulate an existing observation whose authenticated identity lacks an admission record.
			id, err := admissionIdentity("sender", server.Identity{Mode: server.ModePSK, PSKIdentity: "sender-id"})
			if err != nil {
				t.Fatal(err)
			}
			// The dispatcher and daemon use separate connections to this database.
			var busyTimeout int
			if err := db.QueryRow("PRAGMA busy_timeout").Scan(&busyTimeout); err != nil {
				t.Fatal(err)
			}
			if busyTimeout != 5000 {
				t.Fatalf("fixture SQLite busy timeout = %d ms, want 5000 ms", busyTimeout)
			}
			if _, err := db.Exec(`DELETE FROM admission_stable_identities WHERE tenant_id=? AND identity_id=?`, "default", id); err != nil {
				t.Fatal(err)
			}
			hook.admitted.Delete(id)
			sendCount := countReceipts("send")
			if res, err := c.Send(ctx, nodes, lwm2m.FormatSenMLCBOR); err != nil || res.Code != codes.Forbidden {
				t.Fatalf("unadmitted Send: %+v %v", res, err)
			}
			if _, err := c.NotifyRaw(ctx, req.Token, lwm2m.FormatText, []byte("rejected")); err != nil {
				t.Fatal(err)
			}
			// The notification has been ACKed; allow asynchronous webhook dispatch to run.
			time.Sleep(300 * time.Millisecond)
			events, _, err := devices.Events().List("default", store.EventFilter{Type: "lwm2m.notification", Device: "sender", Limit: 10})
			if err != nil {
				t.Fatal(err)
			}
			values, err := devices.State().List("default", "sender", "", []string{notifyPath.String()})
			if err != nil {
				t.Fatal(err)
			}
			if len(events) != 0 || len(values) != 0 || len(received) != 0 {
				t.Fatalf("rejected notify side effects: events=%+v values=%+v deliveries=%d", events, values, len(received))
			}
			if countReceipts("send") != sendCount || countReceipts("notify") != 0 {
				t.Fatal("unadmitted traffic produced a receipt")
			}
			if err := hook.bindings.GrandfatherIdentities(ctx, "default", []string{id}); err != nil {
				t.Fatal(err)
			}
			hook.admitted.Store(id, struct{}{})
			if _, err := c.NotifyRaw(ctx, req.Token, lwm2m.FormatText, []byte("admitted")); err != nil {
				t.Fatal(err)
			}
			select {
			case <-received:
			case <-ctx.Done():
				t.Fatal("admitted webhook not delivered")
			}
			events, _, err = devices.Events().List("default", store.EventFilter{Type: "lwm2m.notification", Device: "sender", Limit: 10})
			if err != nil {
				t.Fatal(err)
			}
			values, err = devices.State().List("default", "sender", "", []string{notifyPath.String()})
			if err != nil {
				t.Fatal(err)
			}
			if n := countReceipts("notify"); n != 1 {
				t.Fatalf("accepted Notify receipts = %d, want 1", n)
			}
			if len(events) != 1 || len(values) != 1 || string(values[0].Value) != `"admitted"` {
				t.Fatalf("admitted notify effects: events=%+v values=%+v", events, values)
			}
			// Cache-hit retransmissions do not reach the handler. A subsequent
			// distinct notification acts as a completion sentinel for each one.
			completed := make(chan server.UplinkCompletion, 8)
			srv.SetUplinkCompletionHookForTest(func(e server.UplinkCompletion) { completed <- e })
			defer srv.SetUplinkCompletionHookForTest(nil)
			for _, n := range []struct {
				seq  uint32
				mid  uint16
				want int
				wait bool
			}{{1000, 62000, 2, true}, {1000, 62000, 2, false}, {1001, 62001, 3, true}, {1002, 62000, 3, false}, {1003, 62002, 4, true}} {
				result, err := c.NotifyRawMID(ctx, req.Token, n.seq, n.mid, lwm2m.FormatText, []byte("wire"))
				if err != nil || result != testclient.NotifyAcked {
					t.Fatalf("notify seq=%d mid=%d: %v %v", n.seq, n.mid, result, err)
				}
				if !n.wait {
					continue
				}
				waitNotifyCompletion(t, ctx, completed, n.mid, "recorded")
				if got := countReceipts("notify"); got != n.want {
					t.Fatalf("notify seq=%d mid=%d: receipts=%d want %d", n.seq, n.mid, got, n.want)
				}
			}
			for i := 0; i < 3; i++ {
				select {
				case <-received:
				case <-ctx.Done():
					t.Fatal("wire notification webhook not delivered")
				}
			}
			// Simulate a persistent receipt database failure after admission.
			// The gap cannot be made durable, so Send must fail closed.
			if err := hook.Close(); err != nil {
				t.Fatal(err)
			}
			if res, err := c.Send(ctx, nodes, lwm2m.FormatSenMLCBOR); err != nil || res.Code != codes.ServiceUnavailable {
				t.Fatalf("Send during receipt failure: %+v %v", res, err)
			}
			select {
			case completion := <-completed:
				if completion.Outcome != "error" {
					t.Fatalf("Send completion = %+v", completion)
				}
			case <-ctx.Done():
				t.Fatal("missing Send completion")
			}
			failCtx, failCancel := context.WithTimeout(context.Background(), time.Second)
			defer failCancel()
			result, notifyErr := c.NotifyRawMID(failCtx, req.Token, 1100, 62003, lwm2m.FormatText, []byte("fail-closed"))
			if notifyErr == nil {
				t.Fatalf("notification received response %v despite failed pending-gap high-water write; want no ACK or RST", result)
			}
			if !errors.Is(notifyErr, context.DeadlineExceeded) {
				t.Fatalf("notification failed for an unexpected reason: %v", notifyErr)
			}
			waitNotifyCompletion(t, ctx, completed, 62003, "error")
			select {
			case <-received:
				t.Fatal("failed notification delivered")
			default:
			}
			if _, ok := devices.Registrations().ByEndpoint("sender"); !ok {
				t.Fatal("registration removed after write failure")
			}
		})
	}
}
