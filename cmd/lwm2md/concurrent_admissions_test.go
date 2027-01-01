package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/admission"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

// -max-concurrent-admissions reaches the server: new devices that register
// faster than the admission service answers all get in over DTLS, and the
// service, which answers 503 above its limit, never sees more calls at once.
func TestMaxConcurrentAdmissionsFlag(t *testing.T) {
	const devices, limit, perSecond, decision = 30, 3, 300, 100 * time.Millisecond
	daemon := func(args ...string) *exec.Cmd {
		// TestAdmissionPostgresDaemon runs main with the policy server's CA.
		return exec.Command(os.Args[0], append([]string{"-test.run=^TestAdmissionPostgresDaemon$", "--"}, args...)...)
	}
	var calls, peak atomic.Int32
	policy := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		defer calls.Add(-1)
		for p := peak.Load(); n > p && !peak.CompareAndSwap(p, n); p = peak.Load() {
		}
		if n > limit {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		var request admission.Request
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
			return
		}
		time.Sleep(decision)
		now := time.Now()
		body, _ := json.Marshal(map[string]any{"tenant_id": request.TenantID, "identity_id": request.IdentityID, "exchange_id": request.ExchangeID, "request_fingerprint": request.RequestFingerprint, "decision": "allow", "decision_id": "decision-" + request.ExchangeID, "issued_at": now.Add(-time.Second), "expires_at": now.Add(time.Minute)})
		id, ts := r.Header.Get("webhook-id"), r.Header.Get("webhook-timestamp")
		h := hmac.New(sha256.New, []byte("response-key"))
		fmt.Fprintf(h, "%s.%s.%s", id, ts, body)
		w.Header().Set("webhook-id", id)
		w.Header().Set("webhook-timestamp", ts)
		w.Header().Set("webhook-signature", "v1,"+base64.StdEncoding.EncodeToString(h.Sum(nil)))
		_, _ = w.Write(body)
	}))
	defer policy.Close()
	dir := t.TempDir()
	ca, path := filepath.Join(dir, "ca.pem"), filepath.Join(dir, "db")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: policy.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	env := append(os.Environ(), admissionDaemonCA+"="+ca, "TEST_ADMISSION_REQUEST=whsec_cmVxdWVzdC1rZXk=", "TEST_ADMISSION_RESPONSE=whsec_cmVzcG9uc2Uta2V5")

	zero := daemon("-max-concurrent-admissions=0")
	zero.Env = env
	if out, err := zero.CombinedOutput(); err == nil || !strings.Contains(string(out), "max-concurrent-admissions must be positive") {
		t.Fatalf("limit 0: got %v: %s", err, out)
	}

	db, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	key := []byte("0123456789abcdef")
	for i := range devices {
		ep := fmt.Sprint("dev-", i)
		if err := db.Security().Put(server.SecurityInfo{Endpoint: ep, PSKIdentity: ep, PSKKey: key}); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	addr, logPath := freeUDPAddr(t), filepath.Join(dir, "log")
	logFile, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	defer logFile.Close()
	cmd := daemon(fmt.Sprint("-max-concurrent-admissions=", limit), "-store=sqlite:"+path, "-registration-store=sqlite",
		"-admission-url="+policy.URL+"/v1/admission-decisions", "-admission-request-key-ref=TEST_ADMISSION_REQUEST", "-admission-response-key-ref=TEST_ADMISSION_RESPONSE",
		"-coaps="+addr, "-coap=", "-bs-coap=", "-bs-coaps=", "-http=", "-bs-http=")
	cmd.Env, cmd.Stdout, cmd.Stderr = env, logFile, logFile
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		b, _ := os.ReadFile(logPath)
		if bytes.Contains(b, []byte("coaps listening on "+addr)) {
			break
		}
		if time.Now().After(end) {
			t.Fatalf("daemon did not start: %s", b)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	var registered atomic.Int32
	start := time.Now()
	for i := range devices {
		wg.Go(func() {
			ep := fmt.Sprint("dev-", i)
			c := testclient.New(testclient.Config{Endpoint: ep})
			defer c.Close()
			if err := c.DialDTLS(addr, testclient.PSKConfig(ep, key)...); err != nil {
				t.Errorf("%s: %v", ep, err)
				return
			}
			if r, err := c.Register(ctx); err != nil || r.Code != codes.Created {
				t.Errorf("%s: %v %v, want 2.01", ep, r, err)
				return
			}
			registered.Add(1)
		})
		time.Sleep(time.Second / perSecond)
	}
	wg.Wait()
	t.Logf("%d of %d devices registered in %v, at most %d calls at once", registered.Load(), devices, time.Since(start), peak.Load())
	if n := peak.Load(); n != limit {
		t.Errorf("%d admission calls at once, want %d", n, limit)
	}
}
