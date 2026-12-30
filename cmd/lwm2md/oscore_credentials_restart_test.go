package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"github.com/fiumaralabs/lwm2m/security/oscore"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/plgd-dev/go-coap/v3/message/codes"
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

func TestOSCORECredentialsSIGKILLRestart(t *testing.T) {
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
	client := &http.Client{Timeout: time.Second}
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
	const route = device + "/credentials"
	cmd := start()
	request("POST", "/v1/devices", `{"endpoint":"pump"}`, http.StatusCreated)
	request("PUT", route, `{"oscore":{"masterSecret":"hex:30313233343536373839616263646566","senderId":"hex:01","recipientId":"hex:02","masterSalt":"hex:03"}}`, http.StatusCreated)
	before := request("GET", route, "", http.StatusOK)
	if !strings.Contains(string(before), `"oscore"`) || strings.Contains(string(before), `"masterSecret"`) || strings.Contains(string(before), `"masterSalt"`) {
		t.Fatalf("unexpected credentials response: %s", before)
	}
	unbound := testclient.New(testclient.Config{Endpoint: "unbound"})
	defer unbound.Close()
	if err := unbound.Dial(coap); err != nil {
		t.Fatal(err)
	}
	unboundCtx, cancelUnbound := context.WithTimeout(context.Background(), 5*time.Second)
	unboundResult, unboundErr := unbound.Register(unboundCtx)
	cancelUnbound()
	if unboundErr != nil || unboundResult.Code != codes.Created {
		t.Fatalf("unbound register: %v %v", unboundResult, unboundErr)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.Exec("PRAGMA busy_timeout=5000"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("ALTER TABLE oscore_credentials RENAME TO oscore_credentials_hidden"); err != nil {
		t.Fatal(err)
	}
	plain := testclient.New(testclient.Config{Endpoint: "pump"})
	defer plain.Close()
	if err := plain.Dial(coap); err != nil {
		t.Fatal(err)
	}
	plainCtx, plainCancel := context.WithTimeout(context.Background(), 5*time.Second)
	plainResult, plainErr := plain.Register(plainCtx)
	plainCancel()
	if plainErr != nil || plainResult.Code != codes.ServiceUnavailable {
		t.Fatalf("unprotected register during credential store failure: %v %v", plainResult, plainErr)
	}
	if _, err := db.Exec("ALTER TABLE oscore_credentials_hidden RENAME TO oscore_credentials"); err != nil {
		t.Fatal(err)
	}
	plainCtx, plainCancel = context.WithTimeout(context.Background(), 5*time.Second)
	plainResult, plainErr = plain.Register(plainCtx)
	plainCancel()
	if plainErr != nil || plainResult.Code != codes.Unauthorized {
		t.Fatalf("unprotected provisioned register: %v %v", plainResult, plainErr)
	}
	if err := cmd.Process.Signal(syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	status, ok := cmd.ProcessState.Sys().(syscall.WaitStatus)
	if !ok || !status.Signaled() || status.Signal() != syscall.SIGKILL {
		t.Fatalf("daemon not killed: %v", cmd.ProcessState)
	}
	cmd = start()
	after := request("GET", route, "", http.StatusOK)
	if string(after) != string(before) {
		t.Fatalf("credentials changed after restart: %s vs %s", before, after)
	}
	params := oscore.Params{MasterSecret: []byte("0123456789abcdef"), MasterSalt: []byte{3}, SenderID: []byte{2}, RecipientID: []byte{1}}
	clientContext, err := oscore.New(params)
	if err != nil {
		t.Fatal(err)
	}
	c := testclient.NewOSCORE(testclient.Config{Endpoint: "pump"}, clientContext)
	defer c.Close()
	if err := c.Dial(coap); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	result, err := c.Register(ctx)
	if err != nil || result.Code != codes.Created {
		t.Fatalf("OSCORE register after restart: %v %v", result, err)
	}
	request("DELETE", route, "", http.StatusNoContent)
	request("GET", route, "", http.StatusNotFound)
	ctxRevoked, cancelRevoked := context.WithTimeout(context.Background(), 5*time.Second)
	revoked, revokedErr := c.Update(ctxRevoked, nil)
	cancelRevoked()
	if revokedErr != nil || revoked.Code != codes.Unauthorized || revoked.Protected {
		t.Fatalf("old context after delete: %v %v", revoked, revokedErr)
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	start()
	ctxRestart, cancelRestart := context.WithTimeout(context.Background(), 5*time.Second)
	restarted, restartErr := c.Register(ctxRestart)
	cancelRestart()
	if restartErr != nil || restarted.Code != codes.Unauthorized || restarted.Protected {
		t.Fatalf("old context after delete and restart: %v %v", restarted, restartErr)
	}
	request("DELETE", device, "", http.StatusNoContent)
	request("POST", "/v1/devices", `{"endpoint":"pump"}`, http.StatusCreated)
	request("GET", route, "", http.StatusNotFound)
}
