package main

import (
	"bufio"
	"context"
	"encoding/json"
	"log"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

func TestLogLevels(t *testing.T) {
	if level := os.Getenv("LWM2MD_TEST_LOG_LEVEL"); level != "" {
		if err := configureLogging("json", level); err != nil {
			t.Fatal(err)
		}
		log.Print("legacy-info")
		slog.Debug("debug-message")
		slog.Warn("warn-message")
		return
	}
	for _, tc := range []struct {
		level        string
		want, absent []string
	}{
		{"debug", []string{"legacy-info", "debug-message", "warn-message"}, nil},
		{"info", []string{"legacy-info", "warn-message"}, []string{"debug-message"}},
		{"warn", []string{"warn-message"}, []string{"debug-message", "legacy-info"}},
		{"error", nil, []string{"debug-message", "legacy-info", "warn-message"}},
	} {
		t.Run(tc.level, func(t *testing.T) {
			cmd := exec.Command(os.Args[0], "-test.run=^TestLogLevels$")
			cmd.Env = append(os.Environ(), "LWM2MD_TEST_LOG_LEVEL="+tc.level)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("subprocess: %v: %s", err, out)
			}
			for _, msg := range tc.want {
				if !strings.Contains(string(out), msg) {
					t.Errorf("missing %q in %s", msg, out)
				}
			}
			for _, msg := range tc.absent {
				if strings.Contains(string(out), msg) {
					t.Errorf("unexpected %q in %s", msg, out)
				}
			}
		})
	}
}

func TestLoggingOptions(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "lwm2md")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v: %s", err, out)
	}
	config := filepath.Join(dir, "config.json")
	if err := os.WriteFile(config, []byte(`{"log-format":"bad"}`), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"format", []string{"-log-format=bad"}, `invalid log-format "bad"`},
		{"level", []string{"-log-level=bad"}, `invalid log-level "bad"`},
		{"config", []string{"-config=" + config}, `invalid log-format "bad"`},
		{"override", []string{"-config=" + config, "-log-format=text", "-block-size=1"}, "block-size must be"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := exec.Command(bin, tc.args...).CombinedOutput()
			if err == nil || !strings.Contains(string(out), tc.want) {
				t.Fatalf("output %q, error %v; want %q", out, err, tc.want)
			}
		})
	}
	out, err := exec.Command(bin, "-block-size=1").CombinedOutput()
	if err == nil || !regexp.MustCompile(`^\d{4}/\d\d/\d\d \d\d:\d\d:\d\d block-size must be`).Match(out) {
		t.Fatalf("default text format changed: %q, error %v", out, err)
	}
}

func TestJSONLoggingRegistration(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "lwm2md")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v: %s", err, out)
	}
	udp, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := udp.LocalAddr().String()
	udp.Close()
	logfile, err := os.Create(filepath.Join(dir, "log"))
	if err != nil {
		t.Fatal(err)
	}
	defer logfile.Close()
	cmd := exec.Command(bin, "-log-format=json", "-v", "-coap="+addr, "-coaps=", "-http=", "-bs-coap=", "-bs-coaps=", "-bs-http=")
	cmd.Stdout, cmd.Stderr = logfile, logfile
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		data, _ := os.ReadFile(logfile.Name())
		if strings.Contains(string(data), "coap listening") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("daemon did not start: %s", data)
		}
	}
	c := testclient.New(testclient.Config{Endpoint: "log-test"})
	defer c.Close()
	c.AddObject(3)
	if err := c.Dial(addr); err != nil {
		t.Fatal(err)
	}
	var registered bool
	for i := 0; i < 10; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		r, e := c.Register(ctx)
		cancel()
		if e == nil && r.Code == codes.Created {
			registered = true
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !registered {
		data, _ := os.ReadFile(logfile.Name())
		t.Fatalf("registration failed: %s", data)
	}
	time.Sleep(100 * time.Millisecond)
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	f, err := os.Open(logfile.Name())
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	scan := bufio.NewScanner(f)
	count := 0
	found := false
	for scan.Scan() {
		count++
		var record map[string]any
		if err := json.Unmarshal(scan.Bytes(), &record); err != nil {
			t.Fatalf("invalid JSON line %q: %v", scan.Text(), err)
		}
		for _, key := range []string{"time", "level", "msg"} {
			if _, ok := record[key]; !ok {
				t.Fatalf("missing %s: %s", key, scan.Text())
			}
		}
		if strings.Contains(scan.Text(), "registered log-test") {
			found = true
		}
	}
	if err := scan.Err(); err != nil {
		t.Fatal(err)
	}
	if count < 2 || !found {
		t.Fatalf("missing startup or registration log: lines=%d registration=%v", count, found)
	}
}
