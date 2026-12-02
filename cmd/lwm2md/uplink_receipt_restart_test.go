package main

import (
	"context"
	"database/sql"
	"net"
	"net/http"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/internal/coapwire"
	"github.com/fiumaralabs/lwm2m/link"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
	"github.com/fiumaralabs/lwm2m/testclient"
	dtls "github.com/pion/dtls/v4"
	"github.com/plgd-dev/go-coap/v3/message"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

func TestDaemonSQLiteReceiptRestart(t *testing.T) {
	dir := t.TempDir()
	path, binary := filepath.Join(dir, "db"), filepath.Join(dir, "lwm2md")
	if out, err := exec.Command("go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v: %s", err, out)
	}
	devices, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	key := []byte("0123456789abcdef") // synthetic fixture only
	if err = devices.Security().Put(server.SecurityInfo{Endpoint: "sender", PSKIdentity: "sender-id", PSKKey: key}); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	devices.Registrations().Add(&server.Registration{ID: "restored", Endpoint: "sender", Version: "1.1", Objects: []link.Object{{ID: 3303, Instances: []uint16{0}}}, Lifetime: time.Hour, LastUpdate: now, RegisteredAt: now, Identity: server.Identity{Mode: server.ModePSK, PSKIdentity: "sender-id"}})
	if err = devices.Close(); err != nil {
		t.Fatal(err)
	}
	tcp, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	httpAddr := tcp.Addr().String()
	tcp.Close()
	udp, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	coapsAddr := udp.LocalAddr().String()
	udp.Close()
	remote, err := net.ResolveUDPAddr("udp", coapsAddr)
	if err != nil {
		t.Fatal(err)
	}
	httpClient := &http.Client{Timeout: time.Second}
	defer httpClient.CloseIdleConnections()
	start := func() *exec.Cmd {
		t.Helper()
		cmd := exec.Command(binary, "-store=sqlite:"+path, "-registration-store=sqlite", "-http="+httpAddr, "-coap=", "-coaps="+coapsAddr, "-bs-coap=", "-bs-coaps=", "-bs-http=", "-admission-url=https://example.com/v1/admission-decisions", "-admission-request-key-ref=FIXTURE_REQUEST", "-admission-response-key-ref=FIXTURE_RESPONSE")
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
			r, err := httpClient.Get("http://" + httpAddr + "/readyz")
			if err == nil {
				r.Body.Close()
				if r.StatusCode == 200 {
					return cmd
				}
			}
		}
		t.Fatal("daemon readiness timed out")
		return nil
	}
	stop := func(cmd *exec.Cmd) {
		t.Helper()
		if err := cmd.Process.Kill(); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("daemon shutdown timed out")
		}
	}
	connect := func(local string) (*dtls.Conn, string) {
		t.Helper()
		p, err := net.ListenPacket("udp", local)
		if err != nil {
			t.Fatal(err)
		}
		addr := p.LocalAddr().String()
		c, err := dtls.Client(p, remote, testclient.PSKConfig("sender-id", key)...)
		if err != nil {
			p.Close()
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close(); p.Close() })
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := c.HandshakeContext(ctx); err != nil {
			t.Fatal(err)
		}
		return c, addr
	}
	format := lwm2m.FormatSenMLJSON
	wire, err := coapwire.Marshal(coapwire.Frame{Type: message.Confirmable, MID: 1234, Msg: server.Message{Code: codes.POST, Path: "/dp", Token: []byte{1, 2}, Format: &format, Payload: []byte(`[{"n":"/3303/0/5700","v":19.5}]`)}})
	if err != nil {
		t.Fatal(err)
	}
	send := func(c *dtls.Conn) {
		t.Helper()
		if err := c.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
			t.Fatal(err)
		}
		if _, err := c.Write(wire); err != nil {
			t.Fatal(err)
		}
		b := make([]byte, 2048)
		n, err := c.Read(b)
		if err != nil {
			t.Fatal(err)
		}
		frame, err := coapwire.Unmarshal(b[:n])
		if err != nil || frame.MID != 1234 || frame.Msg.Code != codes.Changed {
			t.Fatalf("send response: %+v %v", frame, err)
		}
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
	count := func() int {
		t.Helper()
		var n int
		if err := db.QueryRow(`SELECT count(*) FROM admission_uplink_receipts WHERE operation='send'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	first := start()
	// Persisted dedup keys bind the authenticated identity, transport address,
	// and MID for 247 seconds. Reuse the UDP endpoint across DTLS sessions.
	sentAt := time.Now()
	c, local := connect("127.0.0.1:0")
	send(c)
	if n := count(); n != 1 {
		t.Fatalf("first receipt count=%d, want 1", n)
	}
	// Retransmit the identical confirmable datagram before restarting, too.
	send(c)
	if n := count(); n != 1 {
		t.Fatalf("same-session retransmission receipt count=%d, want 1", n)
	}
	stop(first)
	c.Close()
	second := start()
	if n := count(); n != 1 {
		t.Fatalf("persisted receipt count=%d, want 1", n)
	}
	c, localAfter := connect(local)
	if localAfter != local {
		t.Fatalf("client endpoint changed: %s != %s", localAfter, local)
	}
	if time.Since(sentAt) >= 247*time.Second {
		t.Fatal("retransmission exceeded the dedup window")
	}
	send(c)
	if n := count(); n != 1 {
		t.Fatalf("retransmission receipt count=%d, want 1", n)
	}
	stop(second)
}
