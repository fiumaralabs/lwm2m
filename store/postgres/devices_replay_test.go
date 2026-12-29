package postgres_test

import (
	"context"
	"database/sql"
	"net/http"
	"testing"

	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store"
	"github.com/fiumaralabs/lwm2m/store/postgres"
	"github.com/fiumaralabs/lwm2m/store/storetest"
)

func TestDeviceReplayCleanupBounded(t *testing.T) {
	dsn := testDSN(t)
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
	_, err = raw.Exec(`INSERT INTO device_replays(tenant,key,status,header,body,expires)
		SELECT 'other', 'old-' || n, 201, '{}'::bytea, 'body'::bytea, 0 FROM generate_series(1,105) n`)
	if err != nil {
		t.Fatal(err)
	}
	create := func(key string) {
		t.Helper()
		_, _, _, err := db.Devices().ReplayDeviceCreate(context.Background(), "tenant", key, func() (int, http.Header, []byte) {
			return 201, http.Header{}, []byte(key)
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	count := func() int {
		t.Helper()
		var n int
		if err := raw.QueryRow(`SELECT count(*) FROM device_replays WHERE expires=0`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	create("new")
	if got := count(); got != 5 {
		t.Fatalf("expired replays after one create: got %d, want 5", got)
	}
	create("newer")
	if got := count(); got != 0 {
		t.Fatalf("expired replays after second create: got %d, want 0", got)
	}
	var live int
	if err := raw.QueryRow(`SELECT count(*) FROM device_replays WHERE tenant='tenant' AND key IN ('new','newer')`).Scan(&live); err != nil || live != 2 {
		t.Fatalf("live replays: %d, %v", live, err)
	}
}

func TestDeviceReplayContract(t *testing.T) {
	db, err := postgres.OpenDB(testDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	storetest.DeviceReplay(t, db.Devices(), db.Events())
}

func TestDeviceReplayMigrationAppliedOutOfOrder(t *testing.T) {
	dsn := testDSN(t)
	db, err := postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	raw, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	var later int
	if err := raw.QueryRow(`SELECT count(*) FROM schema_migrations WHERE name > '035_device_replays.sql'`).Scan(&later); err != nil || later == 0 {
		t.Fatalf("later migrations missing: %d %v", later, err)
	}
	if _, err := raw.Exec(`DROP TABLE device_replays; DELETE FROM schema_migrations WHERE name='035_device_replays.sql'`); err != nil {
		t.Fatal(err)
	}
	db, err = postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var exists bool
	if err := raw.QueryRow(`SELECT EXISTS (SELECT 1 FROM schema_migrations WHERE name='035_device_replays.sql')`).Scan(&exists); err != nil || !exists {
		t.Fatalf("missing migration: %v", err)
	}
	if _, err := raw.Exec(`SELECT 1 FROM device_replays LIMIT 1`); err != nil {
		t.Fatal(err)
	}
}

func TestDeviceReplayAtomicAndReopen(t *testing.T) {
	for _, security := range []bool{false, true} {
		t.Run(map[bool]string{false: "ordinary", true: "security"}[security], func(t *testing.T) {
			dsn := testDSN(t)
			db, err := postgres.OpenDB(dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.Close() }()
			raw, err := sql.Open("pgx", dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer raw.Close()
			if _, err := raw.Exec(`ALTER TABLE device_replays ADD CONSTRAINT reject_replay CHECK (key <> 'fail')`); err != nil {
				t.Fatal(err)
			}
			create := func(key, endpoint string) error {
				ctx := store.WithDeviceCreateReplay(context.Background(), &store.DeviceCreateReplay{Key: key, Render: func(d store.Device) (int, http.Header, []byte) {
					return 201, http.Header{"Location": {d.Endpoint}}, []byte(d.Endpoint)
				}})
				d := store.Device{Endpoint: endpoint}
				if security {
					_, _, err := db.Devices().CreateDeviceWithSecurity(ctx, "tenant", endpoint, "fp", d, server.SecurityInfo{Endpoint: endpoint})
					return err
				}
				_, _, err := db.Devices().CreateDeviceWithOutcome(ctx, "tenant", endpoint, "fp", d)
				return err
			}
			if err := create("fail", "rolled-back"); err == nil {
				t.Fatal("expected replay insert failure")
			}
			if _, err := db.Devices().Get("tenant", "rolled-back"); err != store.ErrDeviceNotFound {
				t.Fatalf("device survived failed replay insert: %v", err)
			}
			if _, err := db.Devices().GetDeviceCreate(context.Background(), "tenant", "rolled-back"); err != store.ErrNotFound {
				t.Fatalf("outcome survived failed replay insert: %v", err)
			}
			if err := create("success", "saved"); err != nil {
				t.Fatal(err)
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			db, err = postgres.OpenDB(dsn)
			if err != nil {
				t.Fatal(err)
			}
			status, header, body, err := db.Devices().ReplayDeviceCreate(context.Background(), "tenant", "success", func() (int, http.Header, []byte) {
				t.Error("replay ran callback after reopen")
				return 500, nil, nil
			})
			if err != nil || status != 201 || header.Get("Location") != "saved" || string(body) != "saved" {
				t.Fatalf("replay after reopen: %d %v %q %v", status, header, body, err)
			}
		})
	}
}
