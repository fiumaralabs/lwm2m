package apiv1

import (
	"bufio"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store"
	"github.com/fiumaralabs/lwm2m/store/memory"
)

// slotReplayDevices admits a limited number of replays at a time, like the
// PostgreSQL store.
type slotReplayDevices struct {
	*memory.Devices
	slots chan struct{}
}

func (s *slotReplayDevices) ReplayDeviceCreate(ctx context.Context, tenant, key string, run func() (int, http.Header, []byte)) (int, http.Header, []byte, error) {
	select {
	case s.slots <- struct{}{}:
		defer func() { <-s.slots }()
	case <-ctx.Done():
		return 0, nil, nil, ctx.Err()
	}
	return s.Devices.ReplayDeviceCreate(ctx, tenant, key, run)
}

func stalledBodyKeys() Keys {
	keys := deviceKeys()
	entry := keys.entries["test"]
	entry.scopes += "credentials:write,bootstrap:write,"
	keys.entries["test"] = entry
	entry.tenant, entry.hash = "other", sha256.Sum256([]byte("lwm_other_secret"))
	keys.entries["other"] = entry
	return keys
}

// stallBody sends a request whose body never arrives, and returns its
// connection once the handler waits for that body: the server then answers
// "100 Continue".
func stallBody(t *testing.T, addr, method, path, key string) net.Conn {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	fmt.Fprintf(conn, "%s %s HTTP/1.1\r\nHost: test\r\nAuthorization: Bearer lwm_test_secret\r\nIdempotency-Key: %s\r\nContent-Length: 20\r\nExpect: 100-continue\r\n\r\n", method, path, key)
	return conn
}

func awaitContinue(t *testing.T, conn net.Conn) {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil || !strings.Contains(line, "100") {
		t.Fatalf("handler does not read the body: %q, %v", line, err)
	}
	_ = conn.SetReadDeadline(time.Time{})
}

func timedRequest(t *testing.T, method, url, token, key, body string) int {
	t.Helper()
	r, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Authorization", "Bearer "+token)
	if key != "" {
		r.Header.Set("Idempotency-Key", key)
	}
	res, err := (&http.Client{Timeout: 5 * time.Second}).Do(r)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer res.Body.Close()
	_, _ = io.Copy(io.Discard, res.Body)
	return res.StatusCode
}

// Clients that never send their body must not use up the store's replay slots
// (#1030).
func TestStalledDeviceCreatesDoNotBlockOthers(t *testing.T) {
	const slots = 3
	d := &slotReplayDevices{Devices: &memory.Devices{}, slots: make(chan struct{}, slots)}
	srv := httptest.NewServer(New(Options{Keys: stalledBodyKeys(), Devices: d}))
	t.Cleanup(srv.CloseClientConnections)
	for i := range slots {
		awaitContinue(t, stallBody(t, srv.Listener.Addr().String(), "POST", "/v1/devices", fmt.Sprint("stalled-", i)))
	}
	if got := timedRequest(t, "POST", srv.URL+"/v1/devices", "lwm_other_secret", "other", `{"endpoint":"other"}`); got != 201 {
		t.Fatalf("another tenant's create = %d, want 201", got)
	}
}

// Writing credentials locks the tenant's device lifecycle, so the body has to
// be there first.
func TestStalledCredentialWriteDoesNotLockTenant(t *testing.T) {
	for _, path := range []string{"/credentials", "/bootstrap/credentials"} {
		t.Run(path[1:], func(t *testing.T) {
			d := &memory.Devices{}
			for _, ep := range []string{"stalled", "victim"} {
				if _, err := d.Create("default", store.Device{Endpoint: ep}); err != nil {
					t.Fatal(err)
				}
			}
			s := server.New(server.Config{})
			t.Cleanup(func() { s.Close() })
			srv := httptest.NewServer(New(Options{Keys: stalledBodyKeys(), Devices: d, Server: s}))
			t.Cleanup(srv.CloseClientConnections)
			awaitContinue(t, stallBody(t, srv.Listener.Addr().String(), "PUT", "/v1/devices/stalled"+path, ""))
			if got := timedRequest(t, "DELETE", srv.URL+"/v1/devices/victim", "lwm_test_secret", "", ""); got != 204 {
				t.Fatalf("delete = %d, want 204", got)
			}
		})
	}
}

func TestDeviceCreateBodyLimits(t *testing.T) {
	old := bodyReadTimeout
	bodyReadTimeout = 200 * time.Millisecond
	t.Cleanup(func() { bodyReadTimeout = old })
	d := &memory.Devices{}
	srv := httptest.NewServer(New(Options{Keys: stalledBodyKeys(), Devices: d}))
	t.Cleanup(srv.Close)

	conn := stallBody(t, srv.Listener.Addr().String(), "POST", "/v1/devices", "key")
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	answer, err := io.ReadAll(conn) // Until the server closes the connection.
	if err != nil || !strings.Contains(string(answer), "HTTP/1.1 400") {
		t.Fatalf("stalled body: %q, %v; want 400 and a closed connection", answer, err)
	}
	if got := timedRequest(t, "POST", srv.URL+"/v1/devices", "lwm_test_secret", "key", `{"endpoint":"`+strings.Repeat("x", maxJSONBody)+`"}`); got != 413 {
		t.Fatalf("large body = %d, want 413", got)
	}
	// Neither failure is the key's first response.
	if got := timedRequest(t, "POST", srv.URL+"/v1/devices", "lwm_test_secret", "key", `{"endpoint":"device"}`); got != 201 {
		t.Fatalf("retry = %d, want 201", got)
	}
}

type failingReplayDevices struct{ *memory.Devices }

func (failingReplayDevices) ReplayDeviceCreate(context.Context, string, string, func() (int, http.Header, []byte)) (int, http.Header, []byte, error) {
	return 0, nil, nil, errors.New("store down")
}

// A failed store must not look like a successful create (#1032).
func TestDeviceCreateReplayStoreFailure(t *testing.T) {
	h := New(Options{Keys: deviceKeys(), Devices: failingReplayDevices{&memory.Devices{}}})
	r := httptest.NewRequest("POST", "/v1/devices", strings.NewReader(`{"endpoint":"device"}`))
	r.Header.Set("Authorization", "Bearer lwm_test_secret")
	r.Header.Set("Idempotency-Key", "key")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 500 || !strings.Contains(w.Body.String(), `"internal_error"`) || strings.Contains(w.Body.String(), "store down") {
		t.Fatalf("store failure = %d %q, want 500 internal_error", w.Code, w.Body)
	}
}
