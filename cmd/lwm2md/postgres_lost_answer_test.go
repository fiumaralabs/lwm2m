package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/operations"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

// slowCommits makes the COMMIT of a new operation take longer than the call
// timeout of the test. It succeeds although the client gives up, as with a
// synchronous standby that lags.
const slowCommits = `
CREATE FUNCTION slow_commit() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
	PERFORM pg_sleep(3);
	RETURN NULL;
EXCEPTION WHEN query_canceled THEN
	RETURN NULL;
END $$;
CREATE CONSTRAINT TRIGGER slow_commit AFTER INSERT ON operations
	DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION slow_commit();`

type lostAnswerDaemon struct {
	dsn    string
	device *testclient.Client
	send   func(method, path, key, body string) (int, operations.Operation)
}

// startLostAnswerDaemon runs lwm2md with a call timeout of 1 s and the
// registered device "pump".
func startLostAnswerDaemon(t *testing.T) lostAnswerDaemon {
	t.Helper()
	dsn := admissionPostgresDSN(t)
	t.Setenv("LWM2M_POSTGRES_TEST_DSN", dsn)
	keys := filepath.Join(t.TempDir(), "keys")
	if err := os.WriteFile(keys, fmt.Appendf(nil, "key_outage sha256:%x devices:read,devices:write,operations:write", sha256.Sum256([]byte(outageToken))), 0600); err != nil {
		t.Fatal(err)
	}
	d := startOutageDaemon(t, "-postgres-call-timeout=1s", "-api-keys", keys)
	client := &http.Client{Timeout: 20 * time.Second}
	t.Cleanup(client.CloseIdleConnections)
	send := func(method, path, key, body string) (int, operations.Operation) {
		t.Helper()
		req, err := http.NewRequest(method, "http://"+d.httpAddr+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+outageToken)
		if key != "" {
			req.Header.Set("Idempotency-Key", key)
		}
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatal(err)
		}
		var o operations.Operation
		_ = json.Unmarshal(b, &o)
		return res.StatusCode, o
	}
	if code, _ := send("POST", "/v1/devices", "", `{"endpoint":"pump"}`); code != 201 {
		t.Fatalf("create device = %d", code)
	}
	device := testclient.New(testclient.Config{Endpoint: "pump", Version: "1.1"})
	t.Cleanup(func() { device.Close() })
	device.AddObject(3)
	if err := device.Dial(d.coapAddr); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if res, err := device.Register(ctx); err != nil || res.Code != codes.Created {
		t.Fatalf("register = %+v, %v", res, err)
	}
	return lostAnswerDaemon{dsn, device, send}
}

const pumpOperations = "/v1/devices/pump/operations"

// A create that PostgreSQL commits but answers too late is delivered or
// expires as usual, and a retry finds it (#1031).
func TestPostgresLostCreateAnswer(t *testing.T) {
	d := startLostAnswerDaemon(t)
	device, send := d.device, d.send
	db, err := sql.Open("pgx", d.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(slowCommits); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, options string
		want          operations.Status
		executed      int
	}{
		{"default", ``, operations.Succeeded, 1},
		{"reject", `,"whenOffline":"reject"`, operations.Succeeded, 1},
		{"zero TTL", `,"ttlSeconds":0`, operations.Expired, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := len(device.Executed())
			body := `{"type":"execute","path":"/3/0/4"` + tc.options + `}`
			if code, _ := send("POST", pumpOperations, tc.name, body); code != 500 {
				t.Errorf("create without an answer = %d, want 500", code)
			}
			code, o := send("POST", pumpOperations, tc.name, body)
			if code != 202 || o.ID == "" {
				t.Fatalf("retry = %d %+v, want 202", code, o)
			}
			if _, got := send("GET", "/v1/operations/"+o.ID+"?wait=10", "", ""); got.Status != tc.want {
				t.Errorf("status = %s, want %s", got.Status, tc.want)
			}
			if _, again := send("POST", pumpOperations, tc.name, body); again.ID != o.ID {
				t.Errorf("second retry returned %s, want %s", again.ID, o.ID)
			}
			if got := len(device.Executed()) - before; got != tc.executed {
				t.Errorf("executed %d times, want %d", got, tc.executed)
			}
		})
	}
}

// The result of an operation is stored after an outage that began while the
// device answered (#1031).
func TestPostgresResultAfterOutage(t *testing.T) {
	d := startLostAnswerDaemon(t)
	created, locked := make(chan struct{}), make(chan struct{})
	var release func()
	d.device.SetOverride(func(testclient.Request) (codes.Code, *lwm2m.ContentFormat, []byte, bool) {
		<-created
		release = lockTable(t, d.dsn, "operations")
		close(locked)
		return 0, nil, nil, false
	})
	code, o := d.send("POST", pumpOperations, "", `{"type":"execute","path":"/3/0/4"}`)
	close(created)
	if code != 202 {
		t.Fatalf("create = %d", code)
	}
	<-locked
	time.Sleep(3 * time.Second) // Longer than one call may take.
	release()
	if _, got := d.send("GET", "/v1/operations/"+o.ID+"?wait=10", "", ""); got.Status != operations.Succeeded {
		t.Errorf("status after the outage = %q, want succeeded", got.Status)
	}
	if got := len(d.device.Executed()); got != 1 {
		t.Errorf("executed %d times, want 1", got)
	}
}

// A registration lookup that fails says nothing about the request (#1031).
func TestPostgresFailedLookupIsNotABadRequest(t *testing.T) {
	d := startLostAnswerDaemon(t)
	const write = `{"type":"write","format":"senml-cbor","values":[{"path":"/3/0/14","type":"string","value":"+01:00"}]}`
	release := lockTable(t, d.dsn, "registrations")
	code, _ := d.send("POST", pumpOperations, "write", write)
	release()
	if code != 500 {
		t.Errorf("write without registrations = %d, want 500", code)
	}
	if code, _ := d.send("POST", pumpOperations, "write", write); code != 202 {
		t.Errorf("retried write = %d, want 202", code)
	}
}
