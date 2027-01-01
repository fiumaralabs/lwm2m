package postgres_test

import (
	"context"
	"crypto/rand"
	"net/url"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/fiumaralabs/lwm2m/store"
	"github.com/fiumaralabs/lwm2m/store/postgres"
	"github.com/fiumaralabs/lwm2m/store/storetest"
	"github.com/jackc/pgx/v5"
)

func testDSN(t *testing.T) string {
	t.Helper()
	dsn := os.Getenv("LWM2M_POSTGRES_TEST_DSN")
	if dsn == "" {
		t.Skip("LWM2M_POSTGRES_TEST_DSN is unset")
	}
	ctx := context.Background()
	config, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	schema := "test_" + strings.ToLower(rand.Text()) // the clock can repeat in parallel tests
	if _, err = conn.Exec(ctx, "CREATE SCHEMA "+pgx.Identifier{schema}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := conn.Exec(ctx, "DROP SCHEMA "+pgx.Identifier{schema}.Sanitize()+" CASCADE"); err != nil {
			t.Error(err)
		}
		conn.Close(ctx)
	})
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		u, err := url.Parse(dsn)
		if err != nil {
			t.Fatal(err)
		}
		q := u.Query()
		q.Set("search_path", schema)
		u.RawQuery = strings.ReplaceAll(q.Encode(), "+", "%20") // pgx reads + literally, as libpq does
		return u.String()
	}
	return dsn + " search_path=" + schema
}

// freshDBs returns a function that opens an empty database and closes the
// previous one, for contracts whose sequential subtests each need their own.
// Keeping them all open can take every connection of the server.
func freshDBs(t *testing.T) func() *postgres.DB {
	var open *postgres.DB
	closeOpen := func() {
		if open != nil {
			open.Close()
		}
	}
	t.Cleanup(closeOpen)
	return func() *postgres.DB {
		closeOpen()
		db, err := postgres.OpenDB(testDSN(t))
		if err != nil {
			t.Fatal(err)
		}
		open = db
		return db
	}
}

func TestSettingsContract(t *testing.T) {
	dsn := testDSN(t)
	storetest.Settings(t, func(t *testing.T) store.Settings {
		s, err := postgres.Open(dsn)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		return s
	})
}

func TestMigrationsAndReopen(t *testing.T) {
	dsn := testDSN(t)
	s, err := postgres.Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	want, err := s.Patch("a", []byte(`{"events":{"retentionDays":23}}`), store.WebhookMatch{})
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	s, err = postgres.Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	got, err := s.Get("a")
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("reopen: got %+v want %+v: %v", got, want, err)
	}
}
