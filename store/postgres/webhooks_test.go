package postgres_test

import (
	"testing"

	"github.com/fiumaralabs/lwm2m/store"
	"github.com/fiumaralabs/lwm2m/store/postgres"
	"github.com/fiumaralabs/lwm2m/store/storetest"
)

func TestWebhooksContract(t *testing.T) {
	dsn := testDSN(t)
	t.Run("conformance", func(t *testing.T) {
		storetest.Webhooks(t, func(t *testing.T) store.Webhooks {
			db, err := postgres.OpenDB(dsn)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { db.Close() })
			return db.Webhooks()
		})
	})
}
