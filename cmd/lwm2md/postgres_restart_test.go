package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/operations"
)

func TestPostgresDaemonRestart(t *testing.T) {
	dsn := os.Getenv("LWM2M_POSTGRES_TEST_DSN")
	if dsn == "" {
		t.Skip("LWM2M_POSTGRES_TEST_DSN not set")
	}
	dir := t.TempDir()
	binary := filepath.Join(dir, "lwm2md")
	if out, err := exec.Command("go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v: %s", err, out)
	}
	const token = "lwm_pg_restart_synthetic"
	keyFile := filepath.Join(dir, "keys")
	if err := os.WriteFile(keyFile, []byte(fmt.Sprintf("key_pg sha256:%x admin,devices:read,devices:write,operations:write", sha256.Sum256([]byte(token)))), 0600); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	client := &http.Client{Timeout: time.Second}
	defer client.CloseIdleConnections()
	start := func() *exec.Cmd {
		t.Helper()
		cmd := exec.Command(binary, "-store=postgres:"+dsn, "-http="+addr, "-api-keys="+keyFile, "-coap=127.0.0.1:0", "-coaps=", "-bs-coap=", "-bs-coaps=", "-bs-http=")
		logFile, err := os.CreateTemp(dir, "daemon-*.log")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { logFile.Close() })
		cmd.Stdout, cmd.Stderr = logFile, logFile
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if cmd.ProcessState == nil {
				cmd.Process.Kill()
				cmd.Wait()
			}
		})
		for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(30 * time.Millisecond) {
			res, err := client.Get("http://" + addr + "/readyz")
			if err == nil {
				res.Body.Close()
				if res.StatusCode == 200 {
					return cmd
				}
			}
		}
		t.Fatal("daemon did not become ready; log withheld to protect DSN")
		return nil
	}
	request := func(method, path, body string, want int) string {
		t.Helper()
		req, err := http.NewRequest(method, "http://"+addr+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, err := io.ReadAll(res.Body)
		if err != nil || res.StatusCode != want {
			t.Fatalf("%s: status %d, %s, %v", path, res.StatusCode, b, err)
		}
		return string(b)
	}
	cmd := start()
	endpoint := fmt.Sprintf("pg-restart-%d", time.Now().UnixNano())
	path := "/v1/devices/" + endpoint
	request("POST", "/v1/devices", fmt.Sprintf(`{"endpoint":%q}`, endpoint), 201)
	deviceBefore := request("GET", path, "", 200)
	var op operations.Operation
	if err := json.Unmarshal([]byte(request("POST", path+"/operations", `{"type":"read","paths":["/3/0/0"],"ttlSeconds":3600}`, 202)), &op); err != nil {
		t.Fatal(err)
	}
	opPath := "/v1/operations/" + op.ID
	opBefore := request("GET", opPath, "", 200)
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	cmd.Wait()
	start()
	if got := request("GET", path, "", 200); got != deviceBefore {
		t.Errorf("device changed: before %s after %s", deviceBefore, got)
	}
	if got := request("GET", opPath, "", 200); got != opBefore {
		t.Errorf("operation changed: before %s after %s", opBefore, got)
	}
}
