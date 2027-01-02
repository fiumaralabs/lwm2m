package main

import (
	"crypto/sha256"
	"database/sql"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	paho "github.com/eclipse/paho.mqtt.golang"
	"github.com/fiumaralabs/lwm2m/transport/mqtt"
	mochi "github.com/mochi-mqtt/server/v2"
	"github.com/mochi-mqtt/server/v2/listeners"
	"github.com/mochi-mqtt/server/v2/packets"
)

type openBroker struct{ mochi.HookBase }

func (*openBroker) ID() string { return "open" }
func (*openBroker) Provides(b byte) bool {
	return b == mochi.OnConnectAuthenticate || b == mochi.OnACLCheck
}
func (*openBroker) OnConnectAuthenticate(*mochi.Client, packets.Packet) bool { return true }
func (*openBroker) OnACLCheck(*mochi.Client, string, bool) bool              { return true }

// With -mqtt-broker, lwm2md refuses a Register over MQTT for a device with an
// OSCORE credential, and answers 503 when it cannot read the credentials (#1081).
func TestDaemonMQTTRefusesDeviceWithOSCORECredential(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "lwm2md")
	if out, err := exec.Command("go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v: %s", err, out)
	}
	broker := mochi.New(&mochi.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err := broker.AddHook(new(openBroker), nil); err != nil {
		t.Fatal(err)
	}
	listener := listeners.NewTCP(listeners.Config{ID: "t", Address: "127.0.0.1:0"})
	if err := broker.AddListener(listener); err != nil {
		t.Fatal(err)
	}
	go func() { _ = broker.Serve() }()
	t.Cleanup(func() {
		// mochi's Close can deadlock with a client that disconnects meanwhile.
		for end := time.Now().Add(2 * time.Second); broker.Clients.Len() > 0 && time.Now().Before(end); {
			time.Sleep(5 * time.Millisecond)
		}
		_ = broker.Close()
	})

	const token = "lwm_test_synthetic"
	keys := filepath.Join(dir, "keys")
	if err := os.WriteFile(keys, []byte(fmt.Sprintf("key_test sha256:%x devices:read,devices:write,credentials:write", sha256.Sum256([]byte(token)))), 0600); err != nil {
		t.Fatal(err)
	}
	path, addr := filepath.Join(dir, "devices.db"), freeTCPAddr(t)
	daemonLog, err := os.Create(filepath.Join(dir, "daemon.log"))
	if err != nil {
		t.Fatal(err)
	}
	defer daemonLog.Close()
	cmd := exec.Command(binary, "-store", "sqlite:"+path, "-http", addr, "-api-keys", keys, "-mqtt-broker", "mqtt://"+listener.Address(),
		"-coap="+freeUDPAddr(t), "-coaps=", "-bs-coap=", "-bs-coaps=", "-bs-http=")
	cmd.Stdout, cmd.Stderr = daemonLog, daemonLog
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	client := &http.Client{Timeout: 5 * time.Second}
	defer client.CloseIdleConnections()
	ready := false
	for end := time.Now().Add(20 * time.Second); !ready && time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if res, err := client.Get("http://" + addr + "/readyz"); err == nil {
			res.Body.Close()
			ready = res.StatusCode == http.StatusOK
		}
	}
	if !ready {
		b, _ := os.ReadFile(daemonLog.Name())
		t.Fatalf("daemon not ready: %s", b)
	}
	request := func(method, route, body string) {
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
		if res.StatusCode != http.StatusCreated {
			b, _ := io.ReadAll(res.Body)
			t.Fatalf("%s %s: %d %s", method, route, res.StatusCode, b)
		}
	}
	request("POST", "/v1/devices", `{"endpoint":"pump"}`)
	request("PUT", "/v1/devices/pump/credentials", `{"oscore":{"masterSecret":"hex:30313233343536373839616263646566","senderId":"hex:01","recipientId":"hex:02"}}`)

	device := paho.NewClient(paho.NewClientOptions().AddBroker("tcp://" + listener.Address()).SetClientID("device"))
	done := func(tok paho.Token) {
		t.Helper()
		if !tok.WaitTimeout(10*time.Second) || tok.Error() != nil {
			t.Fatalf("broker: %v", tok.Error())
		}
	}
	done(device.Connect())
	defer device.Disconnect(0)
	results := make(chan *mqtt.Message, 16)
	done(device.Subscribe("lwm2m/rd/#", 1, func(_ paho.Client, pm paho.Message) {
		if m, err := mqtt.Unmarshal(pm.Payload()); err == nil && m.Result != nil {
			results <- m
		}
	}))
	var next uint64
	register := func(ep string, want uint64) {
		t.Helper()
		next++
		op, lt, version := uint64(mqtt.OpRegister), uint64(300), "1.1"
		b, err := mqtt.Marshal(&mqtt.Message{Operation: &op, Token: next, Lifetime: &lt, Version: &version, Payload: []byte("</3/0>")})
		if err != nil {
			t.Fatal(err)
		}
		done(device.Publish("lwm2m/rd/"+ep, 1, false, b))
		select {
		case m := <-results:
			if m.Token != next || *m.Result != want {
				t.Errorf("Register of %s = %d, want %d", ep, *m.Result, want)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("no answer to the Register of %s", ep)
		}
	}
	register("unbound", 201)

	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	exec := func(q string) {
		t.Helper()
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	exec("PRAGMA busy_timeout=5000")
	exec("ALTER TABLE oscore_credentials RENAME TO oscore_credentials_hidden")
	register("pump", 503)
	exec("ALTER TABLE oscore_credentials_hidden RENAME TO oscore_credentials")
	register("pump", 403)
	register("unbound", 201)
	if b, err := os.ReadFile(daemonLog.Name()); err != nil || strings.Contains(string(b), "0123456789abcdef") || strings.Contains(string(b), "30313233343536373839616263646566") {
		t.Errorf("the log has the key (%v)", err)
	}
}
