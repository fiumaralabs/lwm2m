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
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/apiv1"
	"github.com/fiumaralabs/lwm2m/store/memory"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

func TestMemoryBootstrapSessionsRemainEphemeral(t *testing.T) {
	devices := &memory.Devices{}
	first := bootstrapSessions(devices)
	if err := first.Append("default", "pump", apiv1.BootstrapSession{ID: "bs_test", Kind: "request", Status: "succeeded"}); err != nil {
		t.Fatal(err)
	}
	items, _, err := first.ListForDevice("default", "pump", "", 10)
	if err != nil || len(items) != 1 {
		t.Fatalf("same store: %+v, %v", items, err)
	}
	items, _, err = bootstrapSessions(devices).ListForDevice("default", "pump", "", 10)
	if err != nil || len(items) != 0 {
		t.Fatalf("new store: %+v, %v", items, err)
	}
}

func TestSQLiteBootstrapSessionsRestart(t *testing.T) {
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
	client := &http.Client{Timeout: time.Second}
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
	request(bsHTTP, "POST", "/api/bootstrap/pump", `{"servers":{"0":{"shortId":1,"lifetime":86400,"binding":"U"}},"security":{"0":{"uri":"coap://example.com","securityMode":"NO_SEC","serverId":1}}}`, 200)
	c := testclient.NewBootstrap(testclient.Config{Endpoint: "pump"})
	if err := c.Dial(bsCoAP); err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	response, err := c.BootstrapRequest(ctx, c.BootstrapQuery(nil))
	if err != nil || response.Code != codes.Changed {
		t.Fatalf("bootstrap: %v %v", response, err)
	}
	if _, err := c.WaitFinish(ctx); err != nil {
		t.Fatal(err)
	}
	list := func() []apiv1.BootstrapSession {
		t.Helper()
		var page struct {
			Items []apiv1.BootstrapSession `json:"items"`
		}
		b := request(apiAddr, "GET", "/v1/devices/pump/bootstrap/sessions", "", 200)
		if err := json.Unmarshal(b, &page); err != nil {
			t.Fatal(err)
		}
		return page.Items
	}
	var before []apiv1.BootstrapSession
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		before = list()
		if len(before) != 0 {
			break
		}
	}
	if len(before) != 1 || before[0].Kind != "request" || before[0].Status != "succeeded" || len(before[0].Steps) == 0 {
		t.Fatalf("session before restart: %+v", before)
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	start()
	if after := list(); !reflect.DeepEqual(before, after) {
		t.Fatalf("sessions after restart: got %+v, want %+v", after, before)
	}
}
