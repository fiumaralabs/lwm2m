package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/internal/dropproxy"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store/postgres"
	"github.com/fiumaralabs/lwm2m/testclient"
	piondtls "github.com/pion/dtls/v4"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

// When PostgreSQL stops answering, a handshake and a Register must fail in time
// for the device to retry, and succeed once it answers again (#1031).
func TestPostgresSilentOutageFailsFast(t *testing.T) {
	const longest = 6 * time.Second // The default limit would take 10 s.
	dsn := admissionPostgresDSN(t)
	u, err := url.Parse(dsn)
	if err != nil || u.Hostname() == "" {
		t.Skip("needs a URL DSN with a TCP host")
	}
	port := u.Port()
	if port == "" {
		port = "5432"
	}
	key := []byte("0123456789abcdef")
	db, err := postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	err = db.Security().Put(server.SecurityInfo{Endpoint: "secure", PSKIdentity: "secure-id", PSKKey: key})
	db.Close()
	if err != nil {
		t.Fatal(err)
	}
	proxy := dropproxy.New(t, net.JoinHostPort(u.Hostname(), port))
	u.Host = proxy.Addr().String()
	t.Setenv("LWM2M_POSTGRES_TEST_DSN", u.String())
	coaps := freeUDPAddr(t)
	d := startOutageDaemon(t, "-postgres-call-timeout=1s", "-coaps="+coaps)

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	handshake := func() error {
		addr, err := net.ResolveUDPAddr("udp", coaps)
		if err != nil {
			return err
		}
		c, err := piondtls.Dial("udp", addr, append(testclient.PSKConfig("secure-id", key), piondtls.WithFlightInterval(50*time.Millisecond))...)
		if err != nil {
			return err
		}
		defer c.Close()
		ctx, cancel := context.WithTimeout(ctx, 2*longest)
		defer cancel()
		return c.HandshakeContext(ctx)
	}
	plain := testclient.New(testclient.Config{Endpoint: "plain"})
	defer plain.Close()
	plain.AddObject(3)
	if err := plain.Dial(d.coapAddr); err != nil {
		t.Fatal(err)
	}
	register := func() (codes.Code, error) {
		res, err := plain.Register(ctx)
		if err != nil {
			return 0, err
		}
		return res.Code, nil
	}
	if err := handshake(); err != nil {
		t.Fatalf("handshake: %v", err)
	}
	if code, err := register(); err != nil || code != codes.Created {
		t.Fatalf("register: %v, %v", code, err)
	}

	proxy.Drop(true)
	start := time.Now()
	if err := handshake(); err == nil {
		t.Error("handshake succeeded without a database")
	}
	if took := time.Since(start); took > longest {
		t.Errorf("handshake failed after %v", took)
	}
	start = time.Now()
	if code, err := register(); err != nil || code != codes.ServiceUnavailable {
		t.Errorf("register without a database: %v, %v; want 5.03", code, err)
	}
	if took := time.Since(start); took > longest {
		t.Errorf("register answered after %v", took)
	}

	proxy.Restore()
	start = time.Now()
	for {
		err := handshake()
		code, regErr := register()
		if err == nil && regErr == nil && code == codes.Created {
			break
		}
		if time.Since(start) > 2*longest {
			t.Fatalf("after the outage: handshake %v; register %v, %v", err, code, regErr)
		}
	}
	if !d.running() {
		t.Fatal("daemon exited")
	}
}

// Ten idempotent creates without a body took all replay slots (#1030).
func TestPostgresStalledCreatesDoNotBlockOthers(t *testing.T) {
	t.Setenv("LWM2M_POSTGRES_TEST_DSN", admissionPostgresDSN(t))
	keys := filepath.Join(t.TempDir(), "keys")
	if err := os.WriteFile(keys, fmt.Appendf(nil, "key_outage sha256:%x devices:write", sha256.Sum256([]byte(outageToken))), 0600); err != nil {
		t.Fatal(err)
	}
	d := startOutageDaemon(t, "-api-keys", keys)
	create := func(key, headers, body string) *bufio.Reader {
		t.Helper()
		conn, err := net.Dial("tcp", d.httpAddr)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		fmt.Fprintf(conn, "POST /v1/devices HTTP/1.1\r\nHost: test\r\nAuthorization: Bearer %s\r\nIdempotency-Key: %s\r\n%s\r\n%s", outageToken, key, headers, body)
		return bufio.NewReader(conn)
	}
	for i := range postgres.DefaultMaxConns {
		// The handler asks for the body when it starts to read it.
		r := create(fmt.Sprint("stalled-", i), "Content-Length: 20\r\nExpect: 100-continue\r\n", "")
		if i < postgres.DefaultMaxConns/2 {
			if line, err := r.ReadString('\n'); err != nil || !strings.Contains(line, "100") {
				t.Fatalf("stalled create %d: %q, %v", i, line, err)
			}
		}
	}
	body := `{"endpoint":"other"}`
	line, err := create("other", fmt.Sprintf("Content-Length: %d\r\n", len(body)), body).ReadString('\n')
	if err != nil || !strings.Contains(line, "201") {
		t.Fatalf("create next to stalled ones: %q, %v; want 201", line, err)
	}
}
