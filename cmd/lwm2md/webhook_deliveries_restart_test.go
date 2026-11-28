package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/store"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
)

func TestSQLiteWebhookDeliveriesRestart(t *testing.T) {
	dir := t.TempDir()
	binary, dbPath := filepath.Join(dir, "lwm2md"), filepath.Join(dir, "devices.db")
	if out, err := exec.Command("go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v %s", err, out)
	}
	const token, other = "lwm_test_synthetic", "lwm_other_synthetic"
	keys := filepath.Join(dir, "keys")
	if err := os.WriteFile(keys, []byte(fmt.Sprintf("key_test sha256:%x admin", sha256.Sum256([]byte(token)))), 0600); err != nil {
		t.Fatal(err)
	}
	db, err := sqlite.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.APIKeys().Create(store.APIKey{KeyMetadata: store.KeyMetadata{ID: "other", Scopes: []string{"admin"}}, Hash: sha256.Sum256([]byte(other)), Tenant: "other"}); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	client := &http.Client{Timeout: 5 * time.Second}
	defer client.CloseIdleConnections()
	start := func() *exec.Cmd {
		t.Helper()
		cmd := exec.Command(binary, "-store", "sqlite:"+dbPath, "-http", addr, "-api-keys", keys, "-coap=", "-coaps=", "-bs-coap=", "-bs-coaps=", "-bs-http=")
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
			res, err := client.Get("http://" + addr + "/readyz")
			if err == nil {
				res.Body.Close()
				if res.StatusCode == 200 {
					return cmd
				}
			}
		}
		t.Fatal("daemon not ready")
		return nil
	}
	request := func(method, path, body, auth string, want int) []byte {
		t.Helper()
		req, err := http.NewRequest(method, "http://"+addr+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+auth)
		req.Header.Set("Content-Type", "application/json")
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, err := io.ReadAll(res.Body)
		if err != nil || res.StatusCode != want {
			t.Fatalf("%s %s: status %d body %s error %v", method, path, res.StatusCode, b, err)
		}
		return b
	}
	bodies := make(chan []byte, 4)
	entered, release := make(chan struct{}), make(chan struct{})
	var block atomic.Bool
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		bodies <- b
		if block.Load() {
			close(entered)
			<-release
		}
		w.WriteHeader(204)
	}))
	defer receiver.Close()
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	cmd := start()
	var hook struct {
		ID string `json:"id"`
	}
	b := request("POST", "/v1/webhooks", fmt.Sprintf(`{"url":%q,"types":["lwm2m.registration.*"]}`, receiver.URL), token, 201)
	if err := json.Unmarshal(b, &hook); err != nil || hook.ID == "" {
		t.Fatalf("create: %s %v", b, err)
	}
	base := "/v1/webhooks/" + hook.ID
	request("POST", base+"/test", "", token, 200)
	original := <-bodies
	var before struct {
		Items []store.WebhookDelivery `json:"items"`
	}
	b = request("GET", base+"/deliveries", "", token, 200)
	if err := json.Unmarshal(b, &before); err != nil || len(before.Items) != 1 {
		t.Fatalf("history: %s %v", b, err)
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	cmd = start()
	var after struct {
		Items []store.WebhookDelivery `json:"items"`
	}
	b = request("GET", base+"/deliveries", "", token, 200)
	if err := json.Unmarshal(b, &after); err != nil || !reflect.DeepEqual(before, after) {
		t.Fatalf("history after restart: %s %v", b, err)
	}
	request("GET", base+"/deliveries", "", other, 404)
	retry := base + "/deliveries/" + before.Items[0].ID + "/retry"
	request("POST", retry, "", other, 404)
	request("POST", retry, "", token, 200)
	if got := <-bodies; !bytes.Equal(got, original) {
		t.Fatalf("retry envelope changed: %s != %s", got, original)
	}
	b = request("GET", base+"/deliveries", "", token, 200)
	if err := json.Unmarshal(b, &after); err != nil || len(after.Items) != 2 || after.Items[0].Attempt != 2 {
		t.Fatalf("retry history: %s %v", b, err)
	}
	block.Store(true)
	done := make(chan error, 1)
	go func() {
		req, err := http.NewRequest("POST", "http://"+addr+base+"/test", nil)
		if err == nil {
			req.Header.Set("Authorization", "Bearer "+token)
			var res *http.Response
			res, err = client.Do(req)
			if err == nil {
				res.Body.Close()
				if res.StatusCode != 200 {
					err = fmt.Errorf("late test status %d", res.StatusCode)
				}
			}
		}
		done <- err
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("late delivery did not start")
	}
	request("DELETE", base, "", token, 204)
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	db, err = sqlite.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.WebhookDeliveries().Append("default", hook.ID, store.WebhookDelivery{ID: "late", EventID: "late", Envelope: original})
	items, _, err := db.WebhookDeliveries().List("default", hook.ID, "", 10)
	if err != nil || len(items) != 0 {
		t.Fatalf("late delivery resurrected: %+v %v", items, err)
	}
}
