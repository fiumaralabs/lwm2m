package memory_test

import (
	"github.com/fiumaralabs/lwm2m/store/memory"
	"github.com/fiumaralabs/lwm2m/store/storetest"
	"testing"
)

func TestWebhookDeliveriesContract(t *testing.T) {
	hooks, log := memory.NewWebhookDeliveryStores(&memory.Webhooks{})
	storetest.WebhookDeliveries(t, hooks, log)
}
