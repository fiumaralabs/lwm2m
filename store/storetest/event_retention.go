package storetest

import (
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/store"
)

// EventRetention exercises settings changes against a shared clock and real stores.
func EventRetention(t *testing.T, factory func(*testing.T, *time.Time) (store.Events, store.Settings)) {
	t.Helper()
	t.Run("tenant retention and dynamic update", func(t *testing.T) {
		now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		events, settings := factory(t, &now)
		patch := func(tenant, body string) {
			t.Helper()
			if _, err := settings.Patch(tenant, []byte(body), store.WebhookMatch{}); err != nil {
				t.Fatal(err)
			}
		}
		appendEvent := func(tenant string) store.Event {
			t.Helper()
			e, err := events.Append(tenant, "test", "device", nil)
			if err != nil {
				t.Fatal(err)
			}
			return e
		}
		list := func(tenant string, after string, count int, reset bool) {
			t.Helper()
			got, r, err := events.List(tenant, store.EventFilter{Limit: 10, After: after})
			if err != nil || len(got) != count || r != reset {
				t.Errorf("%s after %s: got %d reset=%v err=%v, want %d reset=%v", tenant, after, len(got), r, err, count, reset)
			}
		}
		patch("short", `{"events":{"retentionDays":1}}`)
		patch("long", `{"events":{"retentionDays":30}}`)
		a := appendEvent("short")
		appendEvent("short")
		appendEvent("long")
		appendEvent("default")
		now = now.Add(2 * 24 * time.Hour)
		list("short", a.Sequence, 0, true)
		list("long", "", 1, false)
		list("default", "", 1, false)
		appendEvent("short")
		now = now.Add(6 * 24 * time.Hour)
		list("default", "", 0, false)
		list("long", "", 1, false)
		patch("long", `{"events":{"retentionDays":1}}`)
		list("long", "", 0, false)
		appendEvent("long")
		now = now.Add(2 * 24 * time.Hour)
		appendEvent("long")
		list("long", "", 1, false)
	})
}
