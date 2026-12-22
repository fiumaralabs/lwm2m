package postgres_test

import (
	"testing"

	"github.com/fiumaralabs/lwm2m/store/postgres"
	"github.com/fiumaralabs/lwm2m/store/storetest"
)

func TestWebhookDeliveriesContract(t *testing.T) {
	db, err := postgres.OpenDB(testDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	t.Run("conformance", func(t *testing.T) {
		storetest.WebhookDeliveries(t, db.Webhooks(), db.WebhookDeliveries())
	})
}
