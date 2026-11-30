package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestDaemonOSCORECapability(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "lwm2md")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v: %s", err, out)
	}
	const token = "lwm_test_capability_synthetic"
	keys := filepath.Join(dir, "keys")
	if err := os.WriteFile(keys, []byte(fmt.Sprintf("key_test sha256:%x admin", sha256.Sum256([]byte(token)))), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, store string
		want        bool
	}{{"memory", "memory", false}, {"sqlite", "sqlite:" + filepath.Join(dir, "devices.db"), true}} {
		t.Run(tc.name, func(t *testing.T) {
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			addr := ln.Addr().String()
			ln.Close()
			cmd := exec.Command(bin, "-store="+tc.store, "-http="+addr, "-api-keys="+keys, "-coap=127.0.0.1:0", "-coaps=", "-bs-coap=", "-bs-coaps=", "-bs-http=")
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
			client := &http.Client{Timeout: time.Second}
			defer client.CloseIdleConnections()
			deadline := time.Now().Add(8 * time.Second)
			for time.Now().Before(deadline) {
				req, _ := http.NewRequest("GET", "http://"+addr+"/v1/info", nil)
				req.Header.Set("Authorization", "Bearer "+token)
				res, err := client.Do(req)
				if err != nil {
					time.Sleep(20 * time.Millisecond)
					continue
				}
				var info struct {
					Capabilities map[string]bool `json:"capabilities"`
				}
				err = json.NewDecoder(res.Body).Decode(&info)
				res.Body.Close()
				if err != nil || res.StatusCode != 200 {
					t.Fatalf("status=%d decode=%v", res.StatusCode, err)
				}
				if got, ok := info.Capabilities["oscore"]; !ok || got != tc.want {
					t.Fatalf("oscore=%v present=%v want=%v", got, ok, tc.want)
				}
				return
			}
			t.Fatal("daemon unavailable")
		})
	}
}
