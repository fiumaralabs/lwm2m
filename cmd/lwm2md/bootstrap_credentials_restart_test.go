package main

import (
	"crypto/sha256"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestBootstrapCredentialsSIGKILLRestart(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "lwm2md")
	if out, err := exec.Command("go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v: %s", err, out)
	}
	const token = "lwm_test_synthetic"
	keys := filepath.Join(dir, "keys")
	if err := os.WriteFile(keys, []byte(fmt.Sprintf("key_test sha256:%x devices:read,devices:write,credentials:write,bootstrap:write", sha256.Sum256([]byte(token)))), 0600); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	udp, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	coap := udp.LocalAddr().String()
	udp.Close()
	path := filepath.Join(dir, "devices.db")
	// Requests must outlast SQLite's 5s busy timeout while waiting for locks.
	client := &http.Client{Timeout: 10 * time.Second}
	defer client.CloseIdleConnections()
	start := func() *exec.Cmd {
		t.Helper()
		cmd := exec.Command(binary, "-store", "sqlite:"+path, "-http", addr, "-api-keys", keys, "-coap="+coap, "-coaps=", "-bs-coap=", "-bs-coaps=", "-bs-http=")
		log, err := os.CreateTemp(dir, "daemon-*.log")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = log.Close() })
		cmd.Stdout, cmd.Stderr = log, log
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if cmd.ProcessState == nil {
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
			}
		})
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			res, err := client.Get("http://" + addr + "/readyz")
			if err == nil {
				res.Body.Close()
				if res.StatusCode == http.StatusOK {
					return cmd
				}
			}
			time.Sleep(20 * time.Millisecond)
		}
		b, _ := os.ReadFile(log.Name())
		t.Fatalf("daemon not ready: %s", b)
		return nil
	}
	request := func(method, route, body string, want int) []byte {
		t.Helper()
		req, err := http.NewRequest(method, "http://"+addr+route, strings.NewReader(body))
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
			t.Fatalf("%s %s: status=%d body=%s error=%v", method, route, res.StatusCode, b, err)
		}
		return b
	}
	const device = "/v1/devices/pump"
	const route = device + "/bootstrap/credentials"
	cmd := start()
	request("POST", "/v1/devices", `{"endpoint":"pump"}`, http.StatusCreated)
	request("PUT", route, `{"psk":{"identity":"factory","key":"hex:000102030405060708090a0b0c0d0e0f"}}`, http.StatusCreated)
	before := request("GET", route, "", http.StatusOK)
	if !strings.Contains(string(before), `"identity":"factory"`) || strings.Contains(string(before), `"key"`) {
		t.Fatalf("unexpected credentials response: %s", before)
	}
	if err := cmd.Process.Signal(syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	status, ok := cmd.ProcessState.Sys().(syscall.WaitStatus)
	if !ok || !status.Signaled() || status.Signal() != syscall.SIGKILL {
		t.Fatalf("daemon not killed: %v", cmd.ProcessState)
	}
	start()
	after := request("GET", route, "", http.StatusOK)
	if string(after) != string(before) {
		t.Fatalf("credentials changed after restart: %s vs %s", before, after)
	}
	request("DELETE", device, "", http.StatusNoContent)
	request("POST", "/v1/devices", `{"endpoint":"pump"}`, http.StatusCreated)
	request("GET", route, "", http.StatusNotFound)
}
