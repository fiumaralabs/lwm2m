package main

import (
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// -max-unregistered-peers reaches the CoAP listener: with a limit of 1, the
// second address closes the first, which the daemon logs.
func TestMaxUnregisteredPeersFlag(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "lwm2md")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v: %s", err, out)
	}
	if out, err := exec.Command(bin, "-max-unregistered-peers=0").CombinedOutput(); err == nil || !strings.Contains(string(out), "max-unregistered-peers must be positive") {
		t.Fatalf("limit 0: got %v: %s", err, out)
	}
	addr := freeUDPAddr(t)
	logPath := filepath.Join(t.TempDir(), "log")
	logFile, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	defer logFile.Close()
	cmd := exec.Command(bin, "-max-unregistered-peers=1", "-coap="+addr, "-coaps=", "-bs-coap=", "-bs-coaps=", "-http=", "-bs-http=")
	cmd.Stdout, cmd.Stderr = logFile, logFile
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	waitLog := func(want string) {
		t.Helper()
		var b []byte
		for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
			if b, _ = os.ReadFile(logPath); strings.Contains(string(b), want) {
				return
			}
		}
		t.Fatalf("%q not logged: %s", want, b)
	}
	// Before that, a client socket can get the daemon's port and answer itself.
	waitLog("coap listening on " + addr)
	to, err := net.ResolveUDPAddr("udp", addr)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		c, err := net.DialUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)}, to)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close() // open until the end, so that the addresses differ
		answered := false
		for end := time.Now().Add(10 * time.Second); !answered && time.Now().Before(end); {
			if _, err := c.Write([]byte{0x40, 1, 0x12, byte(i), 0xb1, 'x'}); err != nil { // CON GET /x
				t.Fatal(err)
			}
			_ = c.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
			_, err := c.Read(make([]byte, 100))
			answered = err == nil
		}
		if !answered {
			t.Fatalf("address %d gets no answer", i+1)
		}
	}
	waitLog("1 peers without a registration, the limit")
}
