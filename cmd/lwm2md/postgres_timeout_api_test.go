package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/internal/dropproxy"
	"github.com/fiumaralabs/lwm2m/operations"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store/postgres"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

// lockTable makes every use of table wait until the returned function is called.
func lockTable(t *testing.T, dsn, table string) (release func()) {
	t.Helper()
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback() })
	if _, err := tx.Exec("LOCK TABLE " + table + " IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		if err := tx.Rollback(); err != nil {
			t.Fatal(err)
		}
	}
}

// What API clients get when PostgreSQL does not answer in time (#1031).
func TestPostgresTimeoutAPIAnswers(t *testing.T) {
	t.Parallel()
	dsn := admissionPostgresDSN(t)
	u, err := url.Parse(dsn)
	if err != nil || u.Hostname() == "" {
		t.Skip("needs a URL DSN with a TCP host")
	}
	port := u.Port()
	if port == "" {
		port = "5432"
	}
	proxy := dropproxy.New(t, net.JoinHostPort(u.Hostname(), port))
	u.Host = proxy.Addr().String()
	keys := filepath.Join(t.TempDir(), "keys")
	if err := os.WriteFile(keys, fmt.Appendf(nil, "key_outage sha256:%x devices:read,devices:write,operations:write", sha256.Sum256([]byte(outageToken))), 0600); err != nil {
		t.Fatal(err)
	}
	d := startOutageDaemonDSN(t, u.String(), "-postgres-call-timeout=1s", "-api-keys", keys)
	client := &http.Client{Timeout: time.Minute}
	t.Cleanup(client.CloseIdleConnections)
	send := func(method, path, key, body string) (int, string) {
		req, err := http.NewRequest(method, "http://"+d.httpAddr+path, strings.NewReader(body))
		if err != nil {
			t.Error(err)
			return 0, ""
		}
		req.Header.Set("Authorization", "Bearer "+outageToken)
		if key != "" {
			req.Header.Set("Idempotency-Key", key)
		}
		res, err := client.Do(req)
		if err != nil {
			t.Errorf("%s %s: %v", method, path, err)
			return 0, ""
		}
		defer res.Body.Close()
		b, err := io.ReadAll(res.Body)
		if err != nil {
			t.Error(err)
		}
		return res.StatusCode, string(b)
	}

	// A create that timed out can be retried with the same key. The key is
	// random because its advisory lock covers the whole database, not only this
	// schema: another run of this test would hold it for longer than the limit.
	key := rand.Text()
	release := lockTable(t, dsn, "devices")
	if code, body := send("POST", "/v1/devices", key, `{"endpoint":"pump"}`); code != 500 {
		t.Errorf("create without an answer = %d %s, want 500", code, body)
	}
	release()
	code, first := sendUntilStored(t, send, "/v1/devices", key, `{"endpoint":"pump"}`)
	if code != 201 {
		t.Fatalf("retry = %d %s, want 201", code, first)
	}
	if code, body := sendUntilStored(t, send, "/v1/devices", key, `{"endpoint":"pump"}`); code != 201 || body != first {
		t.Errorf("second retry = %d %s, want the first response", code, body)
	}

	// A read for a connected device is sent once registrations can be read
	// again, without a message from the device.
	device := testclient.New(testclient.Config{Endpoint: "pump"})
	defer device.Close()
	device.AddObject(3)
	if err := device.Dial(d.coapAddr); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if res, err := device.Register(ctx); err != nil || res.Code != codes.Created {
		t.Fatalf("register = %+v, %v", res, err)
	}
	var read operations.Operation
	release = lockTable(t, dsn, "registrations")
	code, answer := send("POST", "/v1/devices/pump/operations", "", `{"type":"read","paths":["/3/0/0"]}`)
	release()
	if err := json.Unmarshal([]byte(answer), &read); err != nil || code != 202 || read.Status != operations.Queued {
		t.Fatalf("read without registrations = %d %s, want it queued", code, answer)
	}
	if _, answer = send("GET", "/v1/operations/"+read.ID+"?wait=30", "", ""); !strings.Contains(answer, `"completedAt"`) {
		t.Errorf("read was not sent after the outage: %s", answer)
	}
	if res, err := device.Deregister(ctx); err != nil || res.Code != codes.Deleted {
		t.Fatalf("deregister = %+v, %v", res, err)
	}

	// A wait that loses the database answers with the operation.
	var id string
	for _, tc := range []struct {
		method string
		want   int
	}{{"POST", 202}, {"GET", 200}} {
		path, body := "/v1/devices/pump/operations?wait=12", `{"type":"read","paths":["/3/0/0"]}`
		if tc.method == "GET" {
			path, body = "/v1/operations/"+id+"?wait=12", ""
		}
		// Late enough that the request waits by then, also on a busy machine.
		drop := time.AfterFunc(3*time.Second, func() { proxy.Drop(true) })
		code, answer := send(tc.method, path, "", body)
		drop.Stop()
		proxy.Restore()
		var op operations.Operation
		if err := json.Unmarshal([]byte(answer), &op); err != nil || code != tc.want || op.ID == "" || op.Status != operations.Queued {
			t.Fatalf("%s during an outage = %d %s, want %d and the queued operation", tc.method, code, answer, tc.want)
		}
		id = op.ID
		for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(50 * time.Millisecond) {
			if code, _ := send("GET", "/v1/operations/"+id, "", ""); code == 200 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("no recovery after the outage")
			}
		}
	}
}

// -postgres-call-timeout also applies to the admission store, which has its
// own connections.
func TestPostgresCallTimeoutAdmission(t *testing.T) {
	t.Parallel()
	dsn := admissionPostgresDSN(t)
	db, err := postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	key := []byte("0123456789abcdef")
	err = db.Security().Put(server.SecurityInfo{Endpoint: "secure", PSKIdentity: "secure-id", PSKKey: key})
	db.Close()
	if err != nil {
		t.Fatal(err)
	}
	coaps := freeUDPAddr(t)
	startOutageDaemonDSN(t, dsn, "-postgres-call-timeout=1s", "-coaps="+coaps,
		"-admission-url=https://127.0.0.1:1/v1/admission-decisions", "-admission-request-key-ref=UNSET_REQUEST_KEY", "-admission-response-key-ref=UNSET_RESPONSE_KEY")
	c := testclient.New(testclient.Config{Endpoint: "secure"})
	defer c.Close()
	c.AddObject(3)
	if err := c.DialDTLS(coaps, testclient.PSKConfig("secure-id", key)...); err != nil {
		t.Fatal(err)
	}
	lockTable(t, dsn, "admission_stable_identities")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	start := time.Now()
	res, err := c.Register(ctx)
	if err != nil || res.Code != codes.ServiceUnavailable {
		t.Fatalf("register = %+v, %v; want 5.03", res, err)
	}
	// The default limit would take 10 s.
	if took := time.Since(start); took < 900*time.Millisecond || took > 6*time.Second {
		t.Errorf("register answered after %v, want about 1 s", took)
	}
}
