package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestPostgresRemainingStoresRestart(t *testing.T) {
	dsn := os.Getenv("LWM2M_POSTGRES_TEST_DSN")
	if dsn == "" {
		t.Skip("LWM2M_POSTGRES_TEST_DSN not set")
	}
	conn, err := pgx.Connect(context.Background(), dsn)
	if err != nil {
		t.Fatal("connect to PostgreSQL")
	}
	schema := fmt.Sprintf("remaining_%d", time.Now().UnixNano())
	if _, err := conn.Exec(context.Background(), "CREATE SCHEMA "+pgx.Identifier{schema}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, err := conn.Exec(context.Background(), "DROP SCHEMA "+pgx.Identifier{schema}.Sanitize()+" CASCADE")
		if err != nil {
			t.Error(err)
		}
		conn.Close(context.Background())
	})
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		u, err := url.Parse(dsn)
		if err != nil {
			t.Fatal("invalid PostgreSQL DSN")
		}
		q := u.Query()
		q.Set("search_path", schema)
		u.RawQuery = strings.ReplaceAll(q.Encode(), "+", "%20") // pgx reads + literally, as libpq does
		dsn = u.String()
	} else {
		dsn += " search_path=" + schema
	}
	dir := t.TempDir()
	binary := filepath.Join(dir, "lwm2md")
	if out, err := exec.Command("go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v: %s", err, out)
	}
	const token = "lwm_remaining_synthetic"
	keys := filepath.Join(dir, "keys")
	if err := os.WriteFile(keys, []byte(fmt.Sprintf("key_remaining sha256:%x admin,jobs:write,devices:read,devices:write", sha256.Sum256([]byte(token)))), 0600); err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	client := &http.Client{Timeout: 10 * time.Second}
	defer client.CloseIdleConnections()
	start := func() *exec.Cmd {
		t.Helper()
		cmd := exec.Command(binary, "-store=postgres:"+dsn, "-http="+addr, "-api-keys="+keys, "-coap=", "-coaps=", "-bs-coap=", "-bs-coaps=", "-bs-http=")
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if cmd.ProcessState == nil {
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
			}
		})
		for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(30 * time.Millisecond) {
			r, err := client.Get("http://" + addr + "/readyz")
			if err == nil {
				r.Body.Close()
				if r.StatusCode == 200 {
					return cmd
				}
			}
		}
		t.Fatal("daemon did not become ready; logs withheld to protect DSN")
		return nil
	}
	request := func(method, route, body, ct string, want int) string {
		t.Helper()
		req, err := http.NewRequest(method, "http://"+addr+route, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", ct)
		r, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		b, err := io.ReadAll(r.Body)
		if err != nil || r.StatusCode != want {
			t.Fatalf("%s %s: got %d want %d: %s (%v)", method, route, r.StatusCode, want, b, err)
		}
		return string(b)
	}
	jsonReq := func(method, route, body string, want int) string {
		return request(method, route, body, "application/json", want)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cert := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	kd, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	pemCert := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	pemKey := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kd}))
	est, err := json.Marshal(map[string]any{"enabled": true, "issuer": map[string]string{"certificate": pemCert, "privateKey": pemKey}, "validityDays": 30, "selector": "env=prod"})
	if err != nil {
		t.Fatal(err)
	}
	cmd := start()
	job := jsonReq("POST", "/v1/jobs", `{"name":"pg-remaining","target":{"devices":["a"]},"action":{"operation":{"type":"read","paths":["/3/0/1"]}},"rollout":{"maxConcurrent":2,"failureThresholdPercent":5},"ttlSeconds":60}`, 201)
	var j struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(job), &j); err != nil || j.ID == "" {
		t.Fatal("invalid job")
	}
	const model = `<LWM2M><Object ObjectType="MODefinition"><Name>Vendor</Name><Description1></Description1><ObjectID>50001</ObjectID><ObjectURN>urn:oma:lwm2m:x:50001</ObjectURN><MultipleInstances>Multiple</MultipleInstances><Mandatory>Optional</Mandatory><Resources><Item ID="0"><Name>Value</Name><Operations>R</Operations><MultipleInstances>Single</MultipleInstances><Mandatory>Optional</Mandatory><Type>String</Type><RangeEnumeration></RangeEnumeration><Units></Units><Description></Description></Item></Resources><Description2></Description2></Object></LWM2M>`
	request("POST", "/v1/models", model, "application/xml", 201)
	profile := jsonReq("POST", "/v1/device-profiles", `{"name":"pg-restart"}`, 201)
	var p struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(profile), &p); err != nil || p.ID == "" {
		t.Fatal("invalid profile")
	}
	jsonReq("PUT", "/v1/est", string(est), 201)
	endpoint := fmt.Sprintf("pg-audit-%d", time.Now().UnixNano())
	jsonReq("POST", "/v1/devices", fmt.Sprintf(`{"endpoint":%q}`, endpoint), 201)
	paths := []string{"/v1/jobs/" + j.ID, "/v1/models/50001", "/v1/device-profiles/" + p.ID, "/v1/est", "/v1/trust-anchors", "/v1/audit-log"}
	before := make([]string, len(paths))
	for i, path := range paths {
		before[i] = jsonReq("GET", path, "", 200)
	}
	var anchorPage struct {
		Items []json.RawMessage `json:"items"`
	}
	if err := json.Unmarshal([]byte(before[4]), &anchorPage); err != nil || len(anchorPage.Items) != 1 || !strings.Contains(before[5], "device.create") {
		t.Fatal("issuer anchor or audit entry missing before restart")
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	start()
	for i, path := range paths {
		after := jsonReq("GET", path, "", 200)
		if before[i] != after {
			t.Errorf("%s changed across restart: before %s after %s", path, before[i], after)
		}
	}
}
