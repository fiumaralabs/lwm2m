package main

import (
	"net"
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
	cmd := exec.Command(bin, "-max-unregistered-peers=1", "-coap="+addr, "-coaps=", "-bs-coap=", "-bs-coaps=", "-http=", "-bs-http=")
	var out strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &out // read after Wait
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	stop := func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }
	for i := range 2 {
		answered := false
		for end := time.Now().Add(10 * time.Second); !answered && time.Now().Before(end); {
			c, err := net.Dial("udp", addr)
			if err != nil {
				stop()
				t.Fatal(err)
			}
			_, _ = c.Write([]byte{0x40, 1, 0x12, byte(i), 0xb1, 'x'}) // CON GET /x
			_ = c.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
			_, err = c.Read(make([]byte, 100))
			answered = err == nil
			_ = c.Close()
		}
		if !answered {
			stop()
			t.Fatalf("address %d gets no answer: %s", i+1, out.String())
		}
	}
	stop()
	if !strings.Contains(out.String(), "1 peers without a registration, the limit") {
		t.Errorf("the limit was not reached: %s", out.String())
	}
}
