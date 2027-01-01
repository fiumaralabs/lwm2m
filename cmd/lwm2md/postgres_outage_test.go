package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

// databaseProxy forwards to PostgreSQL until cut, so a test can take the
// database away from a running daemon without stopping the shared server.
type databaseProxy struct {
	net.Listener
	target string
	mu     sync.Mutex
	down   bool
	conns  []net.Conn
}

func newDatabaseProxy(t *testing.T, target string) *databaseProxy {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &databaseProxy{Listener: ln, target: target}
	t.Cleanup(func() { ln.Close(); p.setDown(true) })
	go func() {
		for {
			in, err := ln.Accept()
			if err != nil {
				return
			}
			p.mu.Lock()
			out, err := net.Dial("tcp", p.target)
			if err != nil || p.down {
				in.Close()
				if err == nil {
					out.Close()
				}
				p.mu.Unlock()
				continue
			}
			p.conns = append(p.conns, in, out)
			p.mu.Unlock()
			go func() { _, _ = io.Copy(out, in); out.Close() }()
			go func() { _, _ = io.Copy(in, out); in.Close() }()
		}
	}()
	return p
}

func (p *databaseProxy) setDown(down bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.down = down
	if down {
		for _, c := range p.conns {
			c.Close()
		}
		p.conns = nil
	}
}

// outageDaemon is a running lwm2md whose PostgreSQL connection can be cut.
type outageDaemon struct {
	proxy              *databaseProxy
	httpAddr, coapAddr string
	client             *http.Client
	exited             chan struct{}
	stop               func()
	terminate          func() error  // sends SIGTERM
	logs               *bytes.Buffer // Read only after stop.
	password           string
}

var outageBinaryDir string

// outageBinary builds lwm2md once for all outage tests.
var outageBinary = sync.OnceValues(func() (string, error) {
	dir, err := os.MkdirTemp("", "lwm2md-test")
	if err != nil {
		return "", err
	}
	outageBinaryDir = dir
	binary := filepath.Join(dir, "lwm2md")
	if out, err := exec.Command("go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		return "", fmt.Errorf("build: %w: %s", err, out)
	}
	return binary, nil
})

func TestMain(m *testing.M) {
	code := m.Run()
	if outageBinaryDir != "" {
		_ = os.RemoveAll(outageBinaryDir)
	}
	os.Exit(code)
}

func startOutageDaemon(t *testing.T, args ...string) *outageDaemon {
	t.Helper()
	dsn := os.Getenv("LWM2M_POSTGRES_TEST_DSN")
	if dsn == "" {
		t.Skip("LWM2M_POSTGRES_TEST_DSN not set")
	}
	return startOutageDaemonDSN(t, dsn, args...)
}

func startOutageDaemonDSN(t *testing.T, dsn string, args ...string) *outageDaemon {
	t.Helper()
	u, err := url.Parse(dsn)
	if err != nil || u.Host == "" {
		t.Skip("needs a URL DSN with a TCP host")
	}
	target := u.Host
	if u.Port() == "" {
		target = net.JoinHostPort(u.Hostname(), "5432")
	}
	d := &outageDaemon{proxy: newDatabaseProxy(t, target), httpAddr: freeTCPAddr(t), coapAddr: freeUDPAddr(t),
		client: &http.Client{Timeout: 5 * time.Second}, exited: make(chan struct{}), logs: &bytes.Buffer{}}
	u.Host = d.proxy.Addr().String()
	if _, set := u.User.Password(); !set { // Trust authentication ignores it.
		u.User = url.UserPassword(u.User.Username(), "outage-test-password")
	}
	d.password, _ = u.User.Password()

	binary, err := outageBinary()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(binary, append([]string{"-store=postgres:" + u.String(), "-registration-store=postgres", "-http=" + d.httpAddr, "-coap=" + d.coapAddr, "-coaps=", "-bs-coap=", "-bs-coaps=", "-bs-http="}, args...)...)
	cmd.Stdout, cmd.Stderr = d.logs, d.logs
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { _ = cmd.Wait(); close(d.exited) }()
	d.stop = func() { _ = cmd.Process.Kill(); <-d.exited }
	d.terminate = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	t.Cleanup(d.stop)
	t.Cleanup(d.client.CloseIdleConnections)
	for deadline := time.Now().Add(10 * time.Second); d.status("/readyz") != http.StatusOK; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("daemon did not become ready; output withheld to protect DSN")
		}
	}
	return d
}

func (d *outageDaemon) status(path string) int {
	res, err := d.client.Get("http://" + d.httpAddr + path)
	if err != nil {
		return 0
	}
	res.Body.Close()
	return res.StatusCode
}

func (d *outageDaemon) running() bool {
	select {
	case <-d.exited:
		return false
	default:
		return true
	}
}

func TestPostgresOutageKeepsDaemonRunning(t *testing.T) {
	d := startOutageDaemon(t)
	proxy, coapAddr, status := d.proxy, d.coapAddr, d.status

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	dial := func(name string) *testclient.Client {
		c := testclient.New(testclient.Config{Endpoint: fmt.Sprintf("%s-%d", name, time.Now().UnixNano())})
		t.Cleanup(func() { c.Close() })
		c.AddObject(3)
		if err := c.Dial(coapAddr); err != nil {
			t.Fatal(err)
		}
		return c
	}
	want := func(step string, code codes.Code, res *testclient.Response, err error) {
		t.Helper()
		if err != nil || res.Code != code {
			t.Fatalf("%s = %+v, %v; want %v", step, res, err, code)
		}
	}
	known, fresh := dial("outage-known"), dial("outage-new")
	res, err := known.Register(ctx)
	want("register", codes.Created, res, err)

	proxy.setDown(true)
	time.Sleep(2500 * time.Millisecond) // Cover the expiry sweep and job runner ticks.
	res, err = fresh.Register(ctx)
	want("register during outage", codes.ServiceUnavailable, res, err)
	res, err = known.Update(ctx, nil, nil)
	want("update during outage", codes.ServiceUnavailable, res, err)
	res, err = known.Deregister(ctx)
	want("deregister during outage", codes.ServiceUnavailable, res, err)
	if got := status("/api/clients"); got != http.StatusServiceUnavailable {
		t.Fatalf("client list during outage = %d, want 503", got)
	}
	if !d.running() {
		t.Fatal("daemon exited during the outage")
	}

	proxy.setDown(false)
	res, err = fresh.Register(ctx)
	want("register after recovery", codes.Created, res, err)
	res, err = known.Update(ctx, nil, nil)
	want("update after recovery", codes.Changed, res, err)
	d.stop()
	if strings.Contains(d.logs.String(), d.password) {
		t.Fatal("daemon logged the DSN password")
	}
}
