package sqlite_test

import (
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/store"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
)

type keyedAppender interface {
	AppendKeyed(string, string, string, string, json.RawMessage) (store.Event, bool, error)
}

func TestReceiptKeyExpiry(t *testing.T) {
	d, err := sqlite.Open(filepath.Join(t.TempDir(), "events.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	ev := d.Events()
	ev.Clock = func() time.Time { return now }
	ev.Retention = time.Hour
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
	path := filepath.Join(t.TempDir(), "events.db")
	d, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	ev := d.Events()
	a, ok := any(ev).(keyedAppender)
	if !ok {
		d.Close()
		t.Fatal("Events does not implement AppendKeyed")
	}
	first, inserted, err := a.AppendKeyed("a", "kind", "device", "key", json.RawMessage(`{"x":1}`))
	if err != nil || !inserted {
		t.Fatalf("first: %v %v", inserted, err)
	}
	check := func(a keyedAppender) {
		t.Helper()
		e, inserted, err := a.AppendKeyed("a", "other", "other", "key", nil)
		if err != nil || inserted || e.ID != first.ID || e.Sequence != first.Sequence || !e.Time.Equal(first.Time) || string(e.Data) != string(first.Data) {
			t.Fatalf("retry: %+v %v %v", e, inserted, err)
		}
	}
	check(a)
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	d, err = sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	ev = d.Events()
	a = any(ev).(keyedAppender)
	check(a)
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
