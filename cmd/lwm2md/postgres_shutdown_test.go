package main

import (
	"context"
	"database/sql"
	"fmt"
	"net"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/internal/dropproxy"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

// When PostgreSQL does not answer, each device gets 5.03 after about one call
// timeout, however many there are, and the daemon still stops (#1054).
func TestPostgresSilentOutageManyDevices(t *testing.T) {
	const (
		devices = 60
		timeout = 2 * time.Second
	)
	for _, registrations := range []string{"memory", "postgres"} {
		t.Run(registrations, func(t *testing.T) {
			t.Parallel()
			dsn := admissionPostgresDSN(t)
			u, err := url.Parse(dsn)
			if err != nil || u.Hostname() == "" {
				t.Skip("needs a URL DSN with a TCP host")
			}
			port := u.Port()
			if port == "" {
				port = "5432"
			}
			proxy := dropproxy.New(t, net.JoinHostPort(u.Hostname(), port))
			u.Host = proxy.Addr().String()
			d := startOutageDaemonDSN(t, u.String(), "-postgres-call-timeout="+timeout.String(), "-registration-store="+registrations)
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			var clients []*testclient.Client
			for i := range devices {
				c := testclient.New(testclient.Config{Endpoint: fmt.Sprint("device-", i)})
				t.Cleanup(func() { c.Close() })
				c.AddObject(3)
				if err := c.Dial(d.coapAddr); err != nil {
					t.Fatal(err)
				}
				if res, err := c.Register(ctx); err != nil || res.Code != codes.Created {
					t.Fatalf("register = %+v, %v", res, err)
				}
				clients = append(clients, c)
			}

			// The daemon handles the next message of a device after the events of
			// its last one, which takes several store calls.
			db, err := sql.Open("pgx", dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			for stored := 0; stored < devices; time.Sleep(10 * time.Millisecond) {
				if err := db.QueryRowContext(ctx, "SELECT count(*) FROM events").Scan(&stored); err != nil {
					t.Fatal(err)
				}
			}
			proxy.Drop(true)
			start := time.Now()
			var wg sync.WaitGroup
			for _, c := range clients {
				wg.Go(func() {
					if res, err := c.Update(ctx, nil, nil); err != nil || res.Code != codes.ServiceUnavailable {
						t.Errorf("update = %+v, %v; want 5.03", res, err)
					}
				})
			}
			wg.Wait()
			if took := time.Since(start); took > 3*timeout {
				t.Errorf("the last of %d devices got its answer after %v", devices, took)
			}

			var pending sync.WaitGroup
			pendingCtx, stopPending := context.WithCancel(ctx)
			defer func() { stopPending(); pending.Wait() }()
			for _, c := range clients {
				pending.Go(func() { _, _ = c.Update(pendingCtx, nil, nil) })
			}
			time.Sleep(timeout / 4) // The daemon has the requests.
			start = time.Now()
			if err := d.terminate(); err != nil {
				t.Fatal(err)
			}
			select {
			case <-d.exited:
				t.Logf("stopped after %v", time.Since(start))
			case <-time.After(2 * timeout):
				t.Errorf("the daemon runs %v after SIGTERM", 2*timeout)
			}
		})
	}
}
