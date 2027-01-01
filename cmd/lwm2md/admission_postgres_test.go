package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/admission"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store/postgres"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

const admissionDaemonCA = "LWM2M_TEST_ADMISSION_DAEMON_CA"

// admissionPostgresDSN returns a DSN for a disposable schema.
func admissionPostgresDSN(t *testing.T) string {
	t.Helper()
	dsn := os.Getenv("LWM2M_POSTGRES_TEST_DSN")
	if dsn == "" {
		t.Skip("LWM2M_POSTGRES_TEST_DSN not set")
	}
	conn, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal("open PostgreSQL")
	}
	schema := "admission_" + strings.ToLower(rand.Text()) // the clock can repeat in parallel tests
	if _, err := conn.Exec("CREATE SCHEMA " + schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		defer conn.Close()
		// PostgreSQL can still run the last query of a daemon that was killed,
		// and the drop can then end in a deadlock with it.
		for attempt := 1; ; attempt++ {
			_, err := conn.Exec("DROP SCHEMA " + schema + " CASCADE")
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == "40P01" && attempt < 5 {
				continue
			}
			if err != nil {
				t.Error(err)
			}
			return
		}
	})
	if !strings.HasPrefix(dsn, "postgres://") && !strings.HasPrefix(dsn, "postgresql://") {
		return dsn + " search_path=" + schema
	}
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal("invalid PostgreSQL DSN")
	}
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = strings.ReplaceAll(q.Encode(), "+", "%20") // pgx reads + literally, as libpq does
	return u.String()
}

// TestAdmissionPostgresDaemon runs main in a child process. The child trusts the
// test decision server's certificate, which a separately built binary cannot do
// on every platform.
func TestAdmissionPostgresDaemon(t *testing.T) {
	if path := os.Getenv(admissionDaemonCA); path != "" {
		ca, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		roots := x509.NewCertPool()
		if !roots.AppendCertsFromPEM(ca) {
			t.Fatal("invalid test CA")
		}
		http.DefaultTransport.(*http.Transport).TLSClientConfig = &tls.Config{RootCAs: roots}
		for i, arg := range os.Args {
			if arg == "--" {
				os.Args = append(os.Args[:1:1], os.Args[i+1:]...)
				break
			}
		}
		main()
		return
	}

	dsn := admissionPostgresDSN(t)
	identityID := func(name string) string {
		id, err := admissionIdentity(name, server.Identity{Mode: server.ModePSK, PSKIdentity: name + "-id"})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	allowedID, deniedID := identityID("allowed"), identityID("denied")
	var allowedCalls, deniedCalls atomic.Int32
	policy := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request admission.Request
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
			return
		}
		decision := "deny"
		switch request.IdentityID {
		case allowedID:
			allowedCalls.Add(1)
			decision = "allow"
		case deniedID:
			deniedCalls.Add(1)
		default:
			t.Errorf("unexpected identity %q", request.IdentityID)
		}
		now := time.Now()
		body, _ := json.Marshal(map[string]any{"tenant_id": request.TenantID, "identity_id": request.IdentityID, "exchange_id": request.ExchangeID, "request_fingerprint": request.RequestFingerprint, "decision": decision, "decision_id": "decision", "issued_at": now.Add(-time.Second), "expires_at": now.Add(time.Minute)})
		id, ts := r.Header.Get("webhook-id"), r.Header.Get("webhook-timestamp")
		h := hmac.New(sha256.New, []byte("response-key"))
		fmt.Fprintf(h, "%s.%s.%s", id, ts, body)
		w.Header().Set("webhook-id", id)
		w.Header().Set("webhook-timestamp", ts)
		w.Header().Set("webhook-signature", "v1,"+base64.StdEncoding.EncodeToString(h.Sum(nil)))
		_, _ = w.Write(body)
	}))
	defer policy.Close()
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: policy.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}

	db, err := postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	key := []byte("0123456789abcdef")
	for _, name := range []string{"allowed", "denied"} {
		if err := db.Security().Put(server.SecurityInfo{Endpoint: name, PSKIdentity: name + "-id", PSKKey: key}); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	count := func(query string) (n int) {
		t.Helper()
		if err := raw.QueryRow(query).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	httpAddr := freeTCPAddr(t)
	coapsAddr := freeUDPAddr(t)
	httpClient := &http.Client{Timeout: time.Second}
	defer httpClient.CloseIdleConnections()

	start := func() (stop func()) {
		t.Helper()
		cmd := exec.Command(os.Args[0], "-test.run=^TestAdmissionPostgresDaemon$", "--",
			"-store=postgres:"+dsn, "-registration-store=postgres",
			"-admission-url="+policy.URL+"/v1/admission-decisions", "-admission-request-key-ref=TEST_ADMISSION_REQUEST", "-admission-response-key-ref=TEST_ADMISSION_RESPONSE",
			"-http="+httpAddr, "-coaps="+coapsAddr, "-coap=", "-bs-coap=", "-bs-coaps=", "-bs-http=")
		cmd.Env = append(os.Environ(), admissionDaemonCA+"="+ca, "TEST_ADMISSION_REQUEST=whsec_cmVxdWVzdC1rZXk=", "TEST_ADMISSION_RESPONSE=whsec_cmVzcG9uc2Uta2V5")
		var output bytes.Buffer
		cmd.Stdout, cmd.Stderr = &output, &output
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		exited := make(chan error, 1)
		go func() { exited <- cmd.Wait() }()
		// The daemon can log its arguments, so keep credentials out of failures.
		logs := func() string { return strings.ReplaceAll(output.String(), dsn, "<dsn>") }
		stopped := false
		t.Cleanup(func() {
			if !stopped {
				_ = cmd.Process.Kill()
				<-exited
			}
		})
		for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
			select {
			case err := <-exited:
				stopped = true
				t.Fatalf("daemon exited: %v\n%s", err, logs())
			default:
			}
			if res, err := httpClient.Get("http://" + httpAddr + "/readyz"); err == nil {
				res.Body.Close()
				if res.StatusCode == http.StatusOK {
					break
				}
			}
			if time.Now().After(deadline) {
				t.Fatal("daemon did not become ready")
			}
		}
		return func() {
			t.Helper()
			if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-exited:
				stopped = true
				if err != nil {
					t.Fatalf("daemon shutdown: %v\n%s", err, logs())
				}
			case <-time.After(20 * time.Second):
				t.Fatal("daemon did not stop")
			}
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	register := func(name string) (*testclient.Client, codes.Code) {
		t.Helper()
		c := testclient.New(testclient.Config{Endpoint: name})
		t.Cleanup(func() { c.Close() })
		c.Set(lwm2m.MustParsePath("/3303/0/5700"), lwm2m.Float(19.5))
		if err := c.DialDTLS(coapsAddr, testclient.PSKConfig(name+"-id", key)...); err != nil {
			t.Fatal(err)
		}
		res, err := c.Register(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return c, res.Code
	}

	stop := start()
	device, code := register("allowed")
	if code != codes.Created {
		t.Fatalf("allowed register: %v", code)
	}
	if _, code := register("denied"); code != codes.ServiceUnavailable {
		t.Fatalf("denied register: %v", code)
	}
	if allowedCalls.Load() != 1 || deniedCalls.Load() == 0 {
		t.Fatalf("policy calls: allowed=%d denied=%d", allowedCalls.Load(), deniedCalls.Load())
	}
	if _, ok := db.Registrations().ByEndpoint("allowed"); !ok {
		t.Fatal("admitted registration was not committed")
	}
	if _, ok := db.Registrations().ByEndpoint("denied"); ok {
		t.Fatal("denied registration was committed")
	}
	nodes := []lwm2m.Node{{Path: lwm2m.MustParsePath("/3303/0/5700"), Kind: lwm2m.KindValue, Value: lwm2m.Float(19.5)}}
	if res, err := device.Send(ctx, nodes, lwm2m.FormatSenMLCBOR); err != nil || res.Code != codes.Changed {
		t.Fatalf("send: %+v %v", res, err)
	}
	if n := count(`SELECT count(*) FROM admission_uplink_receipts WHERE operation='send' AND kind='effect_completed'`); n != 1 {
		t.Fatalf("completed Send receipts = %d, want 1", n)
	}
	for count(`SELECT count(*) FROM uplink_watermark`) == 0 {
		if ctx.Err() != nil {
			t.Fatal("receipt watermark was not advanced")
		}
		time.Sleep(20 * time.Millisecond)
	}
	stop()
	if n := count(`SELECT count(*) FROM admission_receipt_runs WHERE closed=0`); n != 0 {
		t.Fatalf("clean shutdown left %d receipt runs open", n)
	}

	// An admitted device stays admitted across restarts without the policy service.
	policy.Close()
	stop = start()
	if _, code := register("allowed"); code != codes.Created {
		t.Fatalf("register after restart: %v", code)
	}
	stop()
	if n := allowedCalls.Load(); n != 1 {
		t.Fatalf("restart asked for a new decision: calls=%d", n)
	}
	if n := count(`SELECT count(*) FROM admission_receipt_gaps`); n != 0 {
		t.Fatalf("clean restart recorded %d receipt gaps", n)
	}
}
