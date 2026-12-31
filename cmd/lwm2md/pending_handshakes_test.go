package main

import (
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/internal/dtlscoap"
	"github.com/pion/dtls/v4"
)

// -max-pending-handshakes applies to every DTLS listener of the daemon: with a
// limit of 1, a second unfinished handshake cancels the first.
func TestMaxPendingHandshakesFlag(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "lwm2md")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v: %s", err, out)
	}
	if out, err := exec.Command(bin, "-max-pending-handshakes=0").CombinedOutput(); err == nil || !strings.Contains(string(out), "max-pending-handshakes must be positive") {
		t.Fatalf("limit 0: got %v: %s", err, out)
	}
	hello := clientHello(t)
	addrs := []string{freeUDPAddr(t), freeUDPAddr(t), freeUDPAddr(t)}
	logPath := filepath.Join(dir, "log")
	logFile, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	defer logFile.Close()
	cmd := exec.Command(bin, "-max-pending-handshakes=1", "-coaps="+addrs[0], "-bs-coaps="+addrs[1], "-fw-coaps="+addrs[2],
		"-coap=", "-bs-coap=", "-http=", "-bs-http=")
	cmd.Stdout, cmd.Stderr = logFile, logFile
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	logged := func(want string) bool {
		for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
			if b, _ := os.ReadFile(logPath); strings.Contains(string(b), want) {
				return true
			}
		}
		return false
	}
	for i, name := range []string{"coaps", "bs coaps", "fw coaps"} {
		if !logged(name + " listening on " + addrs[i]) {
			t.Fatalf("%s did not start", name)
		}
		var first string
		for j := range 2 {
			c, err := net.Dial("udp", addrs[i])
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			if j == 0 {
				first = c.LocalAddr().String()
			}
			if _, err := c.Write(hello); err != nil {
				t.Fatal(err)
			}
			_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
			if _, err := c.Read(make([]byte, 2048)); err != nil { // the server's first flight
				t.Fatalf("%s: handshake %d not started: %v", name, j+1, err)
			}
		}
		if !logged(first + ": handshake failed: too many pending handshakes") {
			t.Errorf("%s: the first handshake was not cancelled", name)
		}
	}
}

// clientHello returns the first datagram of a DTLS client.
func clientHello(t *testing.T) []byte {
	t.Helper()
	sink, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer sink.Close()
	c, err := dtls.Dial("udp", sink.LocalAddr().(*net.UDPAddr), dtls.WithCipherSuites(dtlscoap.CipherSuites()[0]),
		dtlscoap.WithClientPSK([]byte("id"), []byte("0123456789abcdef")))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = c.HandshakeContext(ctx) }()
	buf := make([]byte, 2048)
	_ = sink.SetReadDeadline(time.Now().Add(5 * time.Second))
	n, _, err := sink.ReadFrom(buf)
	if err != nil {
		t.Fatal(err)
	}
	return buf[:n]
}
