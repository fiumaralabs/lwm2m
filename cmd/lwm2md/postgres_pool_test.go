package main

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

// -postgres-max-conns reaches the pool: with a limit of 2, ten registering
// devices use two connections for their credential lookups, and all succeed.
func TestPostgresMaxConnsFlag(t *testing.T) {
	const limit, devices = 2, 10
	dsn := admissionPostgresDSN(t)
	t.Setenv("LWM2M_POSTGRES_TEST_DSN", dsn)
	d := startOutageDaemon(t, fmt.Sprintf("-postgres-max-conns=%d", limit))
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

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	done := make(chan error, devices)
	for i := range devices {
		c := testclient.New(testclient.Config{Endpoint: fmt.Sprintf("pool-%d", i)})
		defer c.Close()
		c.AddObject(3)
		if err := c.Dial(d.coapAddr); err != nil {
			t.Fatal(err)
		}
		go func() {
			res, err := c.Register(ctx)
			if err == nil && res.Code != codes.Created {
				err = fmt.Errorf("register: %v", res.Code)
			}
			done <- err
		}()
	}
	// Once the pool is full, keep sampling: a larger one would grow further.
	var peak int
	var full time.Time
	for deadline := time.Now().Add(10 * time.Second); full.IsZero() || time.Since(full) < 500*time.Millisecond; time.Sleep(10 * time.Millisecond) {
		var blocked int
		if err := gate.QueryRow(`SELECT count(*) FROM pg_locks WHERE relation='security'::regclass AND NOT granted`).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		peak = max(peak, blocked)
		if full.IsZero() && blocked >= limit {
			full = time.Now()
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d of %d connections blocked", blocked, limit)
		}
	}
	if err := gate.Commit(); err != nil {
		t.Fatal(err)
	}
	for range devices {
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
	if peak != limit {
		t.Errorf("%d connections in use, want %d", peak, limit)
	}
}
