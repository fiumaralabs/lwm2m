package main

import (
	"database/sql"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store/postgres"
)

// Admitted devices that register at the same time each need a connection while
// they wait for the registrations table lock. They must queue for the capped
// pool instead of taking every connection the server allows.
func TestAdmissionPostgresPoolCap(t *testing.T) {
	for _, limit := range []int{defaultAdmissionPostgresMaxConns, 1} {
		t.Run(fmt.Sprint(limit), func(t *testing.T) {
			const devices = 40
			dsn := admissionPostgresDSN(t)
			db, err := postgres.OpenDB(dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			raw, err := sql.Open("pgx", dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer raw.Close()

			// The name tells the hook's connections apart from the other pools.
			name := fmt.Sprintf("admission-pool-%d", time.Now().UnixNano())
			hook, err := buildAdmissionHook(admissionSettings{
				URL: "https://example.com/v1/admission-decisions", Timeout: time.Second,
				RequestKeyRef: "UNSET_REQUEST_KEY", ResponseKeyRef: "UNSET_RESPONSE_KEY",
				PostgresMaxConns: limit,
			}, "postgres:"+withApplicationName(t, dsn, name))
			if err != nil {
				t.Fatal(err)
			}
			defer hook.Close()

			var contexts []server.RegisterContext
			var ids []string
			for i := range devices {
				endpoint := fmt.Sprintf("device-%d", i)
				identity := server.Identity{Mode: server.ModePSK, PSKIdentity: endpoint}
				id, err := admissionIdentity(endpoint, identity)
				if err != nil {
					t.Fatal(err)
				}
				ids = append(ids, id)
				contexts = append(contexts, server.RegisterContext{Endpoint: endpoint, Identity: identity})
			}
			if err := hook.store().GrandfatherIdentities(t.Context(), "default", ids); err != nil {
				t.Fatal(err)
			}
			registrations := newAdmittingRegistrations(db.Registrations().(Registrations), hook)

			gate, err := raw.Begin()
			if err != nil {
				t.Fatal(err)
			}
			defer gate.Rollback()
			if _, err := gate.Exec(`LOCK TABLE registrations IN SHARE ROW EXCLUSIVE MODE`); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, devices)
			for i, c := range contexts {
				go func() {
					_, err := registrations.AddCheckedContext(c, &server.Registration{ID: fmt.Sprint(i), Endpoint: c.Endpoint, Identity: c.Identity})
					done <- err
				}()
			}

			// Once the pool is full of blocked registrations, keep sampling so
			// that an uncapped pool has time to grow past the limit.
			var peak int
			var full time.Time
			for deadline := time.Now().Add(10 * time.Second); full.IsZero() || time.Since(full) < 500*time.Millisecond; time.Sleep(5 * time.Millisecond) {
				var open, blocked int
				if err := raw.QueryRow(`SELECT count(*), count(*) FILTER (WHERE wait_event_type='Lock') FROM pg_stat_activity WHERE application_name=$1`, name).Scan(&open, &blocked); err != nil {
					t.Fatal(err)
				}
				peak = max(peak, open)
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
					t.Errorf("register: %v", err)
				}
			}
			if peak != limit {
				t.Errorf("admission pool peaked at %d connections, want %d", peak, limit)
			}
			if n := len(registrations.All()); n != devices {
				t.Errorf("%d registrations committed, want %d", n, devices)
			}
		})
	}
}

func withApplicationName(t *testing.T, dsn, name string) string {
	t.Helper()
	if !strings.HasPrefix(dsn, "postgres://") && !strings.HasPrefix(dsn, "postgresql://") {
		return dsn + " application_name=" + name
	}
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal("invalid PostgreSQL DSN")
	}
	q := u.Query()
	q.Set("application_name", name)
	u.RawQuery = strings.ReplaceAll(q.Encode(), "+", "%20") // pgx reads + literally, as libpq does
	return u.String()
}
