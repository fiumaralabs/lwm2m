package postgres_test

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store"
	"github.com/fiumaralabs/lwm2m/store/postgres"
)

// waitAll fails the test when calls wait for each other's connections forever.
func waitAll(t *testing.T, n int, done <-chan error) {
	t.Helper()
	timeout := time.After(30 * time.Second)
	failed := 0
	var first error
	for i := range n {
		select {
		case err := <-done:
			if err != nil {
				failed++
				if first == nil {
					first = err
				}
			}
		case <-timeout:
			t.Fatalf("%d of %d calls are still waiting for a connection", n-i, n)
		}
	}
	if failed > 0 {
		t.Fatalf("%d of %d calls failed, first: %v", failed, n, first)
	}
}

// Every device that registers looks up its credentials. A burst must wait for
// the pool, not open more connections than the server allows (#984). The table
// lock keeps every connection busy, so the result does not depend on timing.
func TestPoolCredentialLookupBurst(t *testing.T) {
	const lookups = 1000
	dsn := testDSN(t)
	db, err := postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Security().Put(server.SecurityInfo{Endpoint: "device", PSKIdentity: "identity", PSKKey: []byte("0123456789abcdef")}); err != nil {
		t.Fatal(err)
	}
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

	security := db.Security()
	done := make(chan error, lookups)
	for i := range lookups {
		go func() {
			lookup, key := security.ByEndpointChecked, "device"
			if i%2 == 0 {
				lookup, key = security.ByPSKIdentityChecked, "identity"
			}
			_, ok, err := lookup(key)
			if err == nil && !ok {
				err = fmt.Errorf("%s not found", key)
			}
			done <- err
		}()
	}
	var blocked int
	for deadline := time.Now().Add(20 * time.Second); blocked < postgres.DefaultMaxConns; time.Sleep(10 * time.Millisecond) {
		// Read in the open transaction: it already has a connection.
		if err := gate.QueryRow(`SELECT count(*) FROM pg_locks WHERE relation='security'::regclass AND NOT granted`).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d lookups blocked, want %d", blocked, postgres.DefaultMaxConns)
		}
	}
	time.Sleep(300 * time.Millisecond) // An unlimited pool keeps growing.
	if err := gate.QueryRow(`SELECT count(*) FROM pg_locks WHERE relation='security'::regclass AND NOT granted`).Scan(&blocked); err != nil {
		t.Fatal(err)
	}
	if blocked != postgres.DefaultMaxConns {
		t.Errorf("%d connections in use, want %d", blocked, postgres.DefaultMaxConns)
	}
	if err := gate.Commit(); err != nil {
		t.Fatal(err)
	}
	waitAll(t, lookups, done)
}

// An idempotent create holds a connection while the create inside it needs
// another one, and its response looks up the registration. Together they must
// not fill the pool and wait for each other.
func TestPoolConcurrentDeviceReplays(t *testing.T) {
	for _, limit := range []int{2, 5} {
		t.Run(fmt.Sprint(limit), func(t *testing.T) {
			const creates = 20
			db, err := postgres.OpenDB(testDSN(t))
			if err != nil {
				t.Fatal(err)
			}
			db.SetMaxConns(limit)
			registrations := db.Registrations()
			done := make(chan error, creates)
			for i := range creates {
				go func() {
					endpoint := fmt.Sprintf("device-%d", i)
					status, _, _, err := db.Devices().ReplayDeviceCreate(context.Background(), "tenant", endpoint, func() (int, http.Header, []byte) {
						ctx := store.WithDeviceCreateReplay(context.Background(), &store.DeviceCreateReplay{Key: endpoint, Render: func(store.Device) (int, http.Header, []byte) {
							registrations.ByEndpoint(endpoint)
							return 201, http.Header{}, nil
						}})
						var err error
						if i%2 == 0 {
							_, _, err = db.Devices().CreateDeviceWithOutcome(ctx, "tenant", endpoint, "", store.Device{Endpoint: endpoint})
						} else {
							_, _, err = db.Devices().CreateDeviceWithSecurity(ctx, "tenant", endpoint, "", store.Device{Endpoint: endpoint}, server.SecurityInfo{Endpoint: endpoint})
						}
						if err != nil {
							return 500, nil, nil
						}
						return 201, http.Header{}, nil
					})
					if err == nil && status != 201 {
						err = fmt.Errorf("status %d", status)
					}
					done <- err
				}()
			}
			waitAll(t, creates, done)
			db.Close() // Not deferred: it would hang after a deadlock.
		})
	}
}

// A replay that cannot get its second connection must fail, not hang, and one
// that waits for its turn must stop with its request.
func TestPoolDeviceReplayLimits(t *testing.T) {
	db, err := postgres.OpenDB(testDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	run := func() (int, http.Header, []byte) { return 201, http.Header{}, nil }
	db.SetMaxConns(1)
	if _, _, _, err := db.Devices().ReplayDeviceCreate(context.Background(), "tenant", "key", run); err == nil {
		t.Error("replay with one connection did not fail")
	}
	db.SetMaxConns(2)
	_, _, _, err = db.Devices().ReplayDeviceCreate(context.Background(), "tenant", "outer", func() (int, http.Header, []byte) {
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		if _, _, _, err := db.Devices().ReplayDeviceCreate(ctx, "tenant", "inner", run); err != context.DeadlineExceeded {
			t.Errorf("waiting replay: %v, want deadline exceeded", err)
		}
		return run()
	})
	if err != nil {
		t.Fatal(err)
	}
}

// The status filter looks up registrations in the same pool.
func TestPoolDeviceListStatusLookup(t *testing.T) {
	db, err := postgres.OpenDB(testDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	// More than one batch, so that List also has to continue after the first.
	const devices = 1100
	for i := range devices {
		if _, err := db.Devices().Create("tenant", store.Device{Endpoint: fmt.Sprintf("device-%04d", i)}); err != nil {
			t.Fatal(err)
		}
	}
	db.SetMaxConns(1)
	registrations := db.Registrations()
	// Only the last devices match, and they do not fit on one page.
	filter := store.DeviceFilter{Status: "on", StatusOf: func(d store.Device) string {
		registrations.ByEndpoint(d.Endpoint)
		if d.Endpoint >= "device-1095" {
			return "on"
		}
		return "off"
	}}
	done := make(chan error, 1)
	go func() {
		first, cursor, err := db.Devices().List("tenant", filter, "", 3)
		if err == nil && (len(first) != 3 || first[0].Endpoint != "device-1095" || cursor == "") {
			err = fmt.Errorf("first page: %d devices, cursor %q", len(first), cursor)
		}
		if err == nil {
			var rest []store.Device
			rest, cursor, err = db.Devices().List("tenant", filter, cursor, 3)
			if err == nil && (len(rest) != 2 || rest[1].Endpoint != "device-1099" || cursor != "") {
				err = fmt.Errorf("second page: %d devices, cursor %q", len(rest), cursor)
			}
		}
		done <- err
	}()
	waitAll(t, 1, done)
	db.Close() // Not deferred: it would hang after a deadlock.
}
