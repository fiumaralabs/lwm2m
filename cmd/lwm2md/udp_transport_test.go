package main

import (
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

// -udp-transport reaches the CoAP listener, and /metrics counts what the lean
// transport sees: it repeats a reply, and does not take a notification.
func TestUDPTransportFlag(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "lwm2md")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v: %s", err, out)
	}
	if out, err := exec.Command(bin, "-udp-transport=other").CombinedOutput(); err == nil || !strings.Contains(string(out), "udp-transport must be gocoap or lean") {
		t.Fatalf("other: got %v: %s", err, out)
	}
	for _, transport := range []string{"gocoap", "lean"} {
		t.Run(transport, func(t *testing.T) {
			addr, httpAddr := freeUDPAddr(t), freeTCPAddr(t)
			logPath := filepath.Join(t.TempDir(), "log")
			logFile, err := os.Create(logPath)
			if err != nil {
				t.Fatal(err)
			}
			defer logFile.Close()
			cmd := exec.Command(bin, "-udp-transport="+transport, "-coap="+addr, "-coaps=", "-bs-coap=", "-bs-coaps=", "-bs-http=", "-http="+httpAddr)
			cmd.Stdout, cmd.Stderr = logFile, logFile
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
			get := func(path string) (int, string) {
				r, err := http.Get("http://" + httpAddr + path)
				if err != nil {
					return 0, ""
				}
				defer r.Body.Close()
				b, _ := io.ReadAll(r.Body)
				return r.StatusCode, string(b)
			}
			for end := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
				if code, _ := get("/readyz"); code == http.StatusOK {
					break
				}
				if time.Now().After(end) {
					b, _ := os.ReadFile(logPath)
					t.Fatalf("not ready: %s", b)
				}
			}
			c, err := net.Dial("udp", addr)
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			for range 2 { // a CON GET /x and its copy
				if _, err := c.Write([]byte{0x40, 1, 0x12, 1, 0xb1, 'x'}); err != nil {
					t.Fatal(err)
				}
				_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
				if _, err := c.Read(make([]byte, 100)); err != nil {
					t.Fatal(err)
				}
			}
			if _, text := get("/metrics"); !strings.Contains(text, `lwm2m_coap_retransmissions_total{direction="inbound"} 1`) {
				t.Errorf("the copy is not counted: %s", text)
			}
			b, _ := os.ReadFile(logPath)
			if lean := strings.Contains(string(b), "udp-transport lean is unfinished"); lean != (transport == "lean") {
				t.Errorf("logged that lean is unfinished: %v", lean)
			}
		})
	}
}
