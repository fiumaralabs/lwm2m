package postgres_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/apiv1"
	"github.com/fiumaralabs/lwm2m/internal/dropproxy"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store/postgres"
)

// proxiedDSN returns a DSN that reaches the test database through a proxy.
func proxiedDSN(t *testing.T, dsn string) (string, *dropproxy.Proxy) {
	t.Helper()
	u, err := url.Parse(dsn)
	if err != nil || u.Hostname() == "" {
		t.Skip("needs a URL DSN with a TCP host")
	}
	port := u.Port()
	if port == "" {
		port = "5432"
	}
	p := dropproxy.New(t, net.JoinHostPort(u.Hostname(), port))
	u.Host = p.Addr().String()
	return u.String(), p
}

// Connections that die silently must not hang the calls that use them, nor the
// calls that wait for a place in the pool (#1031).
func TestSilentlyDroppedConnections(t *testing.T) {
	const conns, limit = 4, time.Second
	// A call waits at most for the registration lock and then for PostgreSQL.
	const longest = 2*limit + time.Second
	dsn := testDSN(t)
	proxied, proxy := proxiedDSN(t, dsn)
	db, err := postgres.OpenDB(proxied)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxConns(conns)
	db.SetCallTimeout(limit)
	security := db.Security()
	registrations := db.Registrations().(*postgres.Registrations)
	if err := security.Put(server.SecurityInfo{Endpoint: "device", PSKIdentity: "identity", PSKKey: []byte("0123456789abcdef")}); err != nil {
		t.Fatal(err)
	}
	reg := &server.Registration{ID: "one", Endpoint: "device", Lifetime: time.Hour}
	if _, err := registrations.AddChecked(reg); err != nil {
		t.Fatal(err)
	}

	calls := []func() error{
		func() error { _, _, err := security.ByPSKIdentityChecked("identity"); return err },
		func() error { _, _, err := security.ByEndpointChecked("device"); return err },
		func() error { _, _, err := registrations.ByEndpointChecked("device"); return err },
		func() error { _, err := registrations.AddChecked(reg); return err },
		func() error {
			_, _, _, err := db.Devices().ReplayDeviceCreate(context.Background(), "tenant", fmt.Sprint(time.Now().UnixNano()), func() (int, http.Header, []byte) {
				return 201, http.Header{}, nil
			})
			return err
		},
	}
	// burst makes n simultaneous calls of each kind and returns how many failed.
	burst := func(step string, n int) (failed int) {
		t.Helper()
		done := make(chan error, n*len(calls))
		for range n {
			for _, call := range calls {
				go func() { done <- call() }()
			}
		}
		timeout := time.After(longest)
		for i := range cap(done) {
			select {
			case err := <-done:
				if err != nil {
					failed++
					if !errors.Is(err, context.DeadlineExceeded) {
						t.Errorf("%s: %v, want deadline exceeded", step, err)
					}
				}
			case <-timeout:
				t.Fatalf("%s: %d of %d calls still wait after %v", step, cap(done)-i, cap(done), longest)
			}
		}
		return failed
	}

	// Lose the whole pool while every connection is waiting for an answer.
	raw, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	gate, err := raw.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer gate.Rollback()
	if _, err := gate.Exec(`LOCK TABLE security IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	inFlight := make(chan error, conns)
	for range conns {
		go func() { inFlight <- calls[0]() }()
	}
	for blocked, deadline := 0, time.Now().Add(limit); blocked < conns; time.Sleep(5 * time.Millisecond) {
		if err := gate.QueryRow(`SELECT count(*) FROM pg_locks WHERE relation='security'::regclass AND NOT granted`).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d of %d connections in use", blocked, conns)
		}
	}
	proxy.Drop(false)
	if err := gate.Rollback(); err != nil {
		t.Fatal(err)
	}
	for range conns {
		select {
		case err := <-inFlight:
			if !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, server.ErrRegistrationUnavailable) {
				t.Errorf("lookup on a lost connection: %v, want an unavailable deadline error", err)
			}
		case <-time.After(longest):
			t.Fatal("lookup on a lost connection hangs")
		}
	}
	if failed := burst("new connections work", 1); failed != 0 {
		t.Errorf("%d calls failed after the lost connections were discarded", failed)
	}

	// Connections lost while idle are noticed without failing the call.
	time.Sleep(1100 * time.Millisecond) // pgx only checks after a second.
	proxy.Drop(false)
	for range conns {
		if err := calls[0](); err != nil {
			t.Errorf("lookup after losing idle connections: %v", err)
		}
	}

	proxy.Drop(true)
	if failed := burst("network down", 20); failed != 20*len(calls) {
		t.Errorf("network down: %d calls failed, want all %d", failed, 20*len(calls))
	}

	proxy.Restore()
	// Connections that were being opened may still be lost ones.
	deadline := time.Now().Add(2 * longest)
	for burst("network restored", 1) != 0 {
		if time.Now().After(deadline) {
			t.Fatal("calls keep failing after the network came back")
		}
	}
}

// Jobs.List panics on a job it cannot decode, and must still return its
// connection (#1032). A leaked one comes back only after the call timeout.
func TestJobsListReleasesConnection(t *testing.T) {
	dsn := testDSN(t)
	db, err := postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxConns(1)
	db.SetCallTimeout(20 * time.Second)
	jobs := db.Jobs()
	for _, id := range []string{"a", "b"} {
		if err := jobs.Create("tenant", apiv1.Job{ID: id, Target: apiv1.JobTarget{Devices: []string{}}, Action: apiv1.JobAction{Operation: []byte(`{}`)}, Rollout: apiv1.JobRollout{MaxConcurrent: 1}, TTLSeconds: 1}); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, err := raw.Exec(`UPDATE jobs SET payload='broken' WHERE id='a'`); err != nil {
		t.Fatal(err)
	}
	func() {
		defer func() {
			if recover() == nil {
				t.Error("List decoded a broken job")
			}
		}()
		jobs.List("tenant")
	}()
	done := make(chan bool, 1)
	go func() { _, ok := jobs.Get("tenant", "b"); done <- ok }()
	select {
	case ok := <-done:
		if !ok {
			t.Error("job b not found")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("List kept the only connection")
	}
}
