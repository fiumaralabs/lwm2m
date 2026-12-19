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
)

func TestMigrateInstallation(t *testing.T) {
	root := t.TempDir()
	source, target := filepath.Join(root, "old"), filepath.Join(root, "new")
	for _, dir := range []string{source, target} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	bin := filepath.Join(root, "lwm2md")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v: %s", err, out)
	}
	const token = "lwm_migration_synthetic"
	keyFile := []byte(fmt.Sprintf("key_migration sha256:%x admin", sha256.Sum256([]byte(token))))
	if err := os.WriteFile(filepath.Join(source, "keys"), keyFile, 0600); err != nil {
		t.Fatal(err)
	}
	copiedKeys, err := os.ReadFile(filepath.Join(source, "keys"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, "keys"), copiedKeys, 0600); err != nil {
		t.Fatal(err)
	}
	address := func(network string) string {
		t.Helper()
		if network == "tcp" {
			l, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer l.Close()
			return l.Addr().String()
		}
		l, err := net.ListenPacket("udp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close()
		return l.LocalAddr().String()
	}
	client := &http.Client{Timeout: time.Second}
	defer client.CloseIdleConnections()
	start := func(dir, httpAddr, coapAddr, coapsAddr, advertised string) {
		t.Helper()
		config := fmt.Sprintf(`{"store":%q,"http":%q,"coap":%q,"coaps":%q,"advertise-coap":%q,"advertise-coaps":%q,"api-keys":%q,"bs-coap":"","bs-coaps":"","bs-http":""}`, "sqlite:"+filepath.Join(dir, "store.db"), httpAddr, coapAddr, coapsAddr, "coap://"+advertised+":5683", "coaps://"+advertised+":5684", filepath.Join(dir, "keys"))
		configPath := filepath.Join(dir, "config.json")
		if err := os.WriteFile(configPath, []byte(config), 0600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(bin, "-config="+configPath, "-registration-store=sqlite")
		cmd.Dir = dir
		log, err := os.Create(filepath.Join(dir, "daemon.log"))
		if err != nil {
			t.Fatal(err)
		}
		defer log.Close()
		cmd.Stdout, cmd.Stderr = log, log
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
		for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
			r, err := client.Get("http://" + httpAddr + "/readyz")
			if err == nil {
				r.Body.Close()
				if r.StatusCode == 200 {
					return
				}
			}
		}
		output, _ := os.ReadFile(filepath.Join(dir, "daemon.log"))
		t.Fatalf("daemon not ready: %s", output)
	}
	request := func(addr, method, path, body string, status int) []byte {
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
		if err != nil || res.StatusCode != status {
			t.Fatalf("%s %s: status %d, body %s, error %v", method, path, res.StatusCode, b, err)
		}
		return b
	}
	oldHTTP, newHTTP := address("tcp"), address("tcp")
	oldCoAP, newCoAP := address("udp"), address("udp")
	oldCoAPS, newCoAPS := address("udp"), address("udp")
	if oldHTTP == newHTTP || oldCoAP == newCoAP || oldCoAPS == newCoAPS || oldCoAP == oldCoAPS || newCoAP == newCoAPS {
		t.Fatal("duplicate ephemeral listener addresses")
	}
	start(source, oldHTTP, oldCoAP, oldCoAPS, "old.example")
	request(oldHTTP, "POST", "/v1/devices", `{"endpoint":"pump","credentials":{"psk":{"identity":"pump-id","key":"hex:000102030405060708090a0b0c0d0e0f"}}}`, 201)
	var op struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(request(oldHTTP, "POST", "/v1/devices/pump/operations", `{"type":"read","paths":["/3/0/0"],"ttlSeconds":3600}`, 202), &op); err != nil || op.ID == "" {
		t.Fatalf("operation: %+v %v", op, err)
	}
	backup := filepath.Join(target, "store.db")
	if out, err := exec.Command(bin, "backup", "-store", filepath.Join(source, "store.db"), "-out", backup).CombinedOutput(); err != nil {
		t.Fatalf("backup: %v: %s", err, out)
	}
	start(target, newHTTP, newCoAP, newCoAPS, "new.example")
	device := request(newHTTP, "GET", "/v1/devices/pump", "", 200)
	if !strings.Contains(string(device), `"endpoint":"pump"`) {
		t.Fatalf("device: %s", device)
	}
	credentials := request(newHTTP, "GET", "/v1/devices/pump/credentials", "", 200)
	if !strings.Contains(string(credentials), `"identity":"pump-id"`) {
		t.Fatalf("credentials: %s", credentials)
	}
	operation := request(newHTTP, "GET", "/v1/operations/"+op.ID, "", 200)
	if !strings.Contains(string(operation), op.ID) {
		t.Fatalf("operation: %s", operation)
	}
	var page struct {
		Items []json.RawMessage `json:"items"`
	}
	if err := json.Unmarshal(request(newHTTP, "GET", "/v1/devices/pump/events", "", 200), &page); err != nil || len(page.Items) == 0 {
		t.Fatalf("events: %v %s", err, page.Items)
	}
	var info struct {
		Endpoints map[string]map[string]string `json:"endpoints"`
	}
	if err := json.Unmarshal(request(newHTTP, "GET", "/v1/info", "", 200), &info); err != nil {
		t.Fatal(err)
	}
	if info.Endpoints["server"]["coap"] != "coap://new.example:5683" || info.Endpoints["server"]["coaps"] != "coaps://new.example:5684" {
		t.Fatalf("advertised endpoints: %+v", info.Endpoints)
	}
}
