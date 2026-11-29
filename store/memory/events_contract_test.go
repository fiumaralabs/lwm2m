package memory_test

import (
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/store"
	"github.com/fiumaralabs/lwm2m/store/memory"
	"github.com/fiumaralabs/lwm2m/store/storetest"
)

func TestEventsTenantRetention(t *testing.T) {
	storetest.EventRetention(t, func(t *testing.T, now *time.Time) (store.Events, store.Settings) {
		settings := &memory.Settings{}
		events := &memory.Events{Clock: func() time.Time { return *now }, Settings: settings}
		return events, settings
	})
}

func TestEventsContract(t *testing.T) {
	storetest.Events(t, func(*testing.T) store.Events { return &memory.Events{} })
}
