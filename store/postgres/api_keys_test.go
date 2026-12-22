package postgres_test

import (
	"testing"

	"github.com/fiumaralabs/lwm2m/store"
	"github.com/fiumaralabs/lwm2m/store/postgres"
	"github.com/fiumaralabs/lwm2m/store/storetest"
)

func TestAPIKeysContract(t *testing.T) {
	dsn := testDSN(t)
	t.Run("conformance", func(t *testing.T) {
		storetest.APIKeys(t, func(t *testing.T) store.APIKeys {
			db, err := postgres.OpenDB(dsn)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { db.Close() })
			return db.APIKeys()
		})
	})
}

func TestSharedDBAndReopen(t *testing.T) {
	dsn := testDSN(t)
	db, err := postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Settings().Patch("tenant", []byte(`{"events":{"retentionDays":23}}`), store.WebhookMatch{}); err != nil {
		t.Fatal(err)
	}
	if err = db.APIKeys().Create(store.APIKey{KeyMetadata: store.KeyMetadata{ID: "shared"}, Tenant: "tenant"}); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.APIKeys().Get("shared"); err != nil {
		t.Fatal(err)
	}
	got, err := db.Settings().Get("tenant")
	if err != nil || got.Events.RetentionDays != 23 {
		t.Fatalf("settings after reopen: %+v, %v", got, err)
	}
}
