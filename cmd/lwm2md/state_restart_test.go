package main

import (
	"context"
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

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/operations"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

func TestSQLiteStateRestart(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "lwm2md")
	if out, err := exec.Command("go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v %s", err, out)
	}
	keys := filepath.Join(dir, "keys")
	const token = "lwm_sqlite_synthetic"
	if err := os.WriteFile(keys, []byte(fmt.Sprintf("key_sqlite sha256:%x admin,devices:read,devices:write,operations:write", sha256.Sum256([]byte(token)))), 0600); err != nil {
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
	coapAddr := udp.LocalAddr().String()
	udp.Close()
	client := &http.Client{Timeout: time.Second}
	defer client.CloseIdleConnections()
	start := func() *exec.Cmd {
		cmd := exec.Command(binary, "-store", "sqlite:"+filepath.Join(dir, "devices.db"), "-http", addr, "-api-keys", keys, "-coap="+coapAddr, "-coaps=", "-bs-coap=", "-bs-coaps=", "-bs-http=")
		logFile, err := os.CreateTemp(dir, "daemon-*.log")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = logFile.Close() })
		cmd.Stdout, cmd.Stderr = logFile, logFile
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if cmd.ProcessState == nil {
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
			}
		})
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			res, err := client.Get("http://" + addr + "/readyz")
			if err == nil {
				res.Body.Close()
				if res.StatusCode == 200 {
					return cmd
				}
			}
			time.Sleep(20 * time.Millisecond)
		}
		b, _ := os.ReadFile(logFile.Name())
		t.Fatalf("daemon did not become ready: %s", b)
		return nil
	}
	authToken := token
	request := func(method, path, body string, want int) string {
		t.Helper()
		req, err := http.NewRequest(method, "http://"+addr+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+authToken)
		req.Header.Set("Content-Type", "application/json")
		if method == "PATCH" {
			req.Header.Set("Content-Type", "application/merge-patch+json")
		}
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
	decode := func(body string) operations.Operation {
		t.Helper()
		var op operations.Operation
		if err := json.Unmarshal([]byte(body), &op); err != nil {
			t.Fatal(err)
		}
		return op
	}
	cmd := start()
	request("PATCH", "/v1/settings", `{"registration":{"autoCreateDevices":true,"defaultProfile":"sensor"}}`, 200)
	auto := testclient.New(testclient.Config{Endpoint: "auto-persisted"})
	defer auto.Close()
	if err := auto.Dial(coapAddr); err != nil {
		t.Fatal(err)
	}
	autoCtx, autoCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer autoCancel()
	if res, err := auto.Register(autoCtx); err != nil || res.Code != codes.Created {
		t.Fatalf("auto registration: %+v %v", res, err)
	}
	request("POST", "/v1/devices", `{"endpoint":"persisted"}`, 201)
	queued := decode(request("POST", "/v1/devices/persisted/operations", `{"type":"read","paths":["/3/0/0"],"ttlSeconds":120}`, 202))
	operationPath := "/v1/operations/" + queued.ID
	c := testclient.New(testclient.Config{Endpoint: "persisted"})
	defer c.Close()
	c.Set(lwm2m.MustParsePath("/3/0/0"), lwm2m.String("restart-pump"))
	delivered := make(chan testclient.Request, 4)
	c.SetOverride(func(r testclient.Request) (codes.Code, *lwm2m.ContentFormat, []byte, bool) {
		select {
		case delivered <- r:
		default:
		}
		return 0, nil, nil, false
	})
	if err := c.Dial(coapAddr); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if res, err := c.Register(ctx); err != nil || res.Code != codes.Created {
		t.Fatalf("register: %+v %v", res, err)
	}
	select {
	case r := <-delivered:
		if r.Code != codes.GET || r.Path != "/3/0/0" {
			t.Fatalf("unexpected delivery: %+v", r)
		}
	case <-ctx.Done():
		t.Fatal("recovered read not delivered")
	}
	var completed operations.Operation
	for {
		completed = decode(request("GET", operationPath, "", 200))
		if completed.Status != operations.Queued && completed.Status != operations.Sent {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatalf("operation not completed: %+v", completed)
		case <-time.After(10 * time.Millisecond):
		}
	}
	if completed.Status != operations.Succeeded {
		t.Fatalf("operation failed: %+v", completed)
	}
	path := "/v1/devices/persisted/state"
	before := request("GET", path, "", 200)
	if !strings.Contains(before, `"value":"restart-pump"`) {
		t.Fatalf("missing value before restart: %s", before)
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	start()
	autoDevice := request("GET", "/v1/devices/auto-persisted", "", 200)
	if !strings.Contains(autoDevice, `"profile":"sensor"`) || !strings.Contains(autoDevice, `"provisioning":"auto"`) {
		t.Fatalf("auto-created device after process restart: %s", autoDevice)
	}
	after := request("GET", path, "", 200)
	if before != after {
		t.Fatalf("state changed across restart: before=%s after=%s", before, after)
	}
}
