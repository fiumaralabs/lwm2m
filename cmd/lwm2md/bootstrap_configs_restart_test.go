package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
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

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

func TestSQLiteBootstrapConfigsRestart(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "lwm2md")
	if out, err := exec.Command("go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v %s", err, out)
	}
	const token = "lwm_test_synthetic"
	keys := filepath.Join(dir, "keys")
	if err := os.WriteFile(keys, []byte(fmt.Sprintf("key_test sha256:%x admin,devices:read,devices:write", sha256.Sum256([]byte(token)))), 0600); err != nil {
		t.Fatal(err)
	}
	address := func(network string) string {
		t.Helper()
		if network == "udp" {
			l, err := net.ListenPacket("udp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer l.Close()
			return l.LocalAddr().String()
		}
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close()
		return l.Addr().String()
	}
	apiAddr, bsHTTP, bsCoAP := address("tcp"), address("tcp"), address("udp")
	// Requests must outlast SQLite's 5s busy timeout while waiting for locks.
	client := &http.Client{Timeout: 10 * time.Second}
	defer client.CloseIdleConnections()
	start := func() *exec.Cmd {
		t.Helper()
		cmd := exec.Command(binary, "-store", "sqlite:"+filepath.Join(dir, "devices.db"), "-http", apiAddr, "-api-keys", keys, "-coap=", "-coaps=", "-bs-coap="+bsCoAP, "-bs-coaps=", "-bs-http="+bsHTTP)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if cmd.ProcessState == nil {
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
			}
		})
		for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
			res, err := client.Get("http://" + apiAddr + "/readyz")
			if err == nil {
				_ = res.Body.Close()
				if res.StatusCode == 200 {
					return cmd
				}
			}
		}
		t.Fatal("daemon did not become ready")
		return nil
	}
	request := func(addr, method, path, body string, want int) []byte {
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
		if err != nil {
			t.Fatal(err)
		}
		if res.StatusCode != want {
			t.Fatalf("%s %s: %d, want %d: %s", method, path, res.StatusCode, want, b)
		}
		return b
	}
	cmd := start()
	request(apiAddr, "POST", "/v1/devices", `{"endpoint":"pump"}`, 201)
	request(apiAddr, "PUT", "/v1/devices/pump/bootstrap", `{"servers":[{"shortServerId":7}]}`, 204)
	request(bsHTTP, "POST", "/api/bootstrap/pump", `{"servers":{"0":{"shortId":1,"lifetime":86400,"binding":"U"}},"security":{"0":{"uri":"coap://example.com","securityMode":"NO_SEC","serverId":1}}}`, 200)
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	cmd = start()
	db, err := sqlite.Open(filepath.Join(dir, "devices.db"))
	if err != nil {
		t.Fatal(err)
	}
	stored, ok := db.BootstrapConfigs().Get("pump")
	if !ok || stored.Security[0].URI != "coap://example.com" || stored.Servers[0].Lifetime != 86400 {
		t.Fatalf("stored bootstrap config: %+v, present=%v", stored, ok)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if got := request(apiAddr, "GET", "/v1/devices/pump/bootstrap", "", 200); !strings.Contains(string(got), `"shortServerId":7`) {
		t.Fatalf("native bootstrap config overwritten: %s", got)
	}
	c := testclient.NewBootstrap(testclient.Config{Endpoint: "pump"})
	if err := c.Dial(bsCoAP); err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	raw, err := sql.Open("sqlite", sqliteTestDSN(filepath.Join(dir, "devices.db")))
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, err := raw.Exec(`UPDATE bootstrap_configs SET config=? WHERE tenant=? AND endpoint=?`, []byte(`{`), "/leshan-bootstrap", "pump"); err != nil {
		t.Fatal(err)
	}
	bad, err := c.BootstrapRequest(ctx, c.BootstrapQuery(nil))
	if err != nil || bad.Code != codes.InternalServerError {
		t.Fatalf("corrupt bootstrap response: %v %v", bad, err)
	}
	pack, err := c.PackRequest(ctx, []string{"ep=pump"}, nil)
	if err != nil || pack.Code != codes.InternalServerError {
		t.Fatalf("corrupt pack response: %v %v", pack, err)
	}
	request(apiAddr, "GET", "/readyz", "", 200)
	request(bsHTTP, "POST", "/api/bootstrap/pump", `{"servers":{"0":{"shortId":1,"lifetime":86400,"binding":"U"}},"security":{"0":{"uri":"coap://example.com","securityMode":"NO_SEC","serverId":1}}}`, 200)
	response, err := c.BootstrapRequest(ctx, c.BootstrapQuery(nil))
	if err != nil || response.Code != codes.Changed {
		t.Fatalf("bootstrap: %v %v", response, err)
	}
	if code, err := c.WaitFinish(ctx); err != nil || code != codes.Changed {
		t.Fatalf("finish: %v %v", code, err)
	}
	if value, ok := c.Get(lwm2m.NewPath(0, 0, 0)); !ok || value.Str != "coap://example.com" {
		t.Fatalf("bootstrap URI: %+v, present=%v", value, ok)
	}
	request(bsHTTP, "DELETE", "/api/bootstrap/pump", "", 204)
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	start()
	request(bsHTTP, "DELETE", "/api/bootstrap/pump", "", 404)
	if got := request(apiAddr, "GET", "/v1/devices/pump/bootstrap", "", 200); !strings.Contains(string(got), `"shortServerId":7`) {
		t.Fatalf("native bootstrap config deleted: %s", got)
	}
}
