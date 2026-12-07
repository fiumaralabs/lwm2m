package memory

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/store"
)

type keyedAppender interface {
	AppendKeyed(string, string, string, string, json.RawMessage) (store.Event, bool, error)
}

func TestReceiptKeyExpiry(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	ev := &Events{Clock: func() time.Time { return now }, Retention: time.Hour}
	first, _, err := ev.AppendKeyed("a", "kind", "device", "key", nil)
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Hour + time.Nanosecond)
	second, inserted, err := ev.AppendKeyed("a", "kind", "device", "key", nil)
	if err != nil || !inserted || first.Sequence == second.Sequence {
		t.Fatalf("expired key: %+v %v %v", second, inserted, err)
	}
}

func TestReceiptKeyedAppend(t *testing.T) {
	ev := &Events{}
	a, ok := any(ev).(keyedAppender)
	if !ok {
		t.Fatal("Events does not implement AppendKeyed")
	}
	first, inserted, err := a.AppendKeyed("a", "kind", "device", "key", json.RawMessage(`{"x":1}`))
	if err != nil || !inserted {
		t.Fatalf("first: %v %v", inserted, err)
	}
	again, inserted, err := a.AppendKeyed("a", "other", "other", "key", nil)
	if err != nil || inserted || first.ID != again.ID || first.Sequence != again.Sequence || !first.Time.Equal(again.Time) || string(first.Data) != string(again.Data) {
		t.Fatalf("retry: %+v %v %v", again, inserted, err)
	}
	for _, c := range []struct{ tenant, key string }{{"a", "other"}, {"b", "key"}, {"a", ""}, {"a", ""}} {
		_, inserted, err := a.AppendKeyed(c.tenant, "kind", "device", c.key, nil)
		if err != nil || !inserted {
			t.Fatalf("distinct %v: %v %v", c, inserted, err)
		}
	}
	got, _, err := ev.List("a", store.EventFilter{Limit: 20})
	if err != nil || len(got) != 4 {
		t.Fatalf("rows=%d err=%v", len(got), err)
	}
}
