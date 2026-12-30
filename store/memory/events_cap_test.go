package memory

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/store"
)

func capSequences(t *testing.T, s *Events, f store.EventFilter) (string, bool) {
	t.Helper()
	got, reset, err := s.List("a", f)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range got {
		out = append(out, strings.TrimLeft(e.Sequence, "0"))
	}
	return strings.Join(out, " "), reset
}

func TestEventCaps(t *testing.T) {
	data := json.RawMessage(`"` + strings.Repeat("x", 998) + `"`)
	size := eventIDLen + len("kind") + len("d") + len(data) + eventOverhead
	for _, tc := range []struct {
		name string
		log  *Events
		want string
	}{
		{"count", &Events{MaxEvents: 3}, "8 9 10"},
		{"bytes", &Events{MaxBytes: 4 * size}, "7 8 9 10"},
		{"bytes just short", &Events{MaxBytes: 4*size - 1}, "8 9 10"},
		{"count before bytes", &Events{MaxEvents: 2, MaxBytes: 4 * size}, "9 10"},
		{"bytes before count", &Events{MaxEvents: 9, MaxBytes: 2 * size}, "9 10"},
		{"newest survives alone", &Events{MaxBytes: 1}, "10"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for range 10 {
				if _, err := tc.log.Append("a", "kind", "d", data); err != nil {
					t.Fatal(err)
				}
			}
			if got, _ := capSequences(t, tc.log, store.EventFilter{Limit: 100}); got != tc.want {
				t.Fatalf("kept %q, want %q", got, tc.want)
			}
			log := tc.log.tenants["a"]
			if want := (len(log.items) - log.head) * size; log.bytes != want {
				t.Fatalf("accounted %d bytes, want %d", log.bytes, want)
			}
		})
	}
	t.Run("per tenant", func(t *testing.T) {
		s := &Events{MaxEvents: 2}
		s.Append("a", "kind", "d", nil)
		for range 5 {
			s.Append("b", "kind", "d", nil)
		}
		if got, _ := capSequences(t, s, store.EventFilter{Limit: 10}); got != "1" {
			t.Fatalf("another tenant evicted events: %q", got)
		}
	})
	t.Run("defaults", func(t *testing.T) {
		s := &Events{}
		for range DefaultMaxEvents + 10 {
			s.Append("a", "kind", "d", nil)
		}
		if got, _ := capSequences(t, s, store.EventFilter{Limit: 1}); got != "11" {
			t.Fatalf("oldest event %q, want 11", got)
		}
	})
}

func TestEventCursorsAfterEviction(t *testing.T) {
	s := &Events{MaxEvents: 4}
	for i := range 10 {
		s.Append("a", []string{"even", "odd"}[i%2], "d", nil)
	}
	cursor := func(n int) string { return fmt.Sprintf("%018d", n) }
	for _, tc := range []struct {
		name   string
		filter store.EventFilter
		want   string
		reset  bool
	}{
		{"evicted cursor", store.EventFilter{After: cursor(2)}, "7 8 9 10", true},
		{"one missed event", store.EventFilter{After: cursor(5)}, "7 8 9 10", true},
		{"last evicted event was read", store.EventFilter{After: cursor(6)}, "7 8 9 10", false},
		{"retained cursor", store.EventFilter{After: cursor(8)}, "9 10", false},
		{"current cursor", store.EventFilter{After: cursor(10)}, "", false},
		{"cursor ahead of the log", store.EventFilter{After: cursor(99)}, "", false},
		{"no cursor", store.EventFilter{}, "7 8 9 10", false},
		{"filtered", store.EventFilter{After: cursor(2), Type: "odd"}, "8 10", true},
		{"history", store.EventFilter{Newest: true, Before: cursor(9)}, "8 7", false},
		{"history below the log", store.EventFilter{Newest: true, Before: cursor(7)}, "", false},
		{"history evicted cursor", store.EventFilter{Newest: true, Before: cursor(3)}, "", false},
	} {
		tc.filter.Limit = 10
		if got, reset := capSequences(t, s, tc.filter); got != tc.want || reset != tc.reset {
			t.Errorf("%s: got %q reset %v, want %q reset %v", tc.name, got, reset, tc.want, tc.reset)
		}
	}
}

func TestEventCapWithRetentionAndKeys(t *testing.T) {
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	now := base
	s := &Events{Clock: func() time.Time { return now }, Retention: time.Hour, MaxEvents: 3}
	add := func(minute int, key string) bool {
		t.Helper()
		now = base.Add(time.Duration(minute) * time.Minute)
		_, inserted, err := s.AppendKeyed("a", "kind", "d", key, json.RawMessage(`1`))
		if err != nil {
			t.Fatal(err)
		}
		return inserted
	}
	for i, key := range []string{"k1", "k2", "k3", "k4"} {
		if !add(10*i, key) {
			t.Fatalf("%s not inserted", key)
		}
	}
	if add(31, "k2") {
		t.Fatal("retained key appended twice")
	}
	if !add(32, "k1") { // Evicts k2.
		t.Fatal("evicted key still deduplicates")
	}
	if n := len(s.tenants["a"].keys); n != 3 {
		t.Fatalf("%d keys for 3 events", n)
	}
	now = base.Add(85 * time.Minute) // k3 at minute 20 expires; k4 and k1 remain.
	if got, reset := capSequences(t, s, store.EventFilter{Limit: 10, After: "000000000000000002"}); got != "4 5" || !reset {
		t.Fatalf("time retention: %q %v", got, reset)
	}
	// A clock rollback leaves a removed event inside the log; eviction passes it.
	add(80, "")
	add(70, "")
	add(100, "")
	now = base.Add(131 * time.Minute) // Only the minute 70 event has expired.
	if got, _ := capSequences(t, s, store.EventFilter{Limit: 10}); got != "6 8" {
		t.Fatalf("rollback: %q", got)
	}
	for range 3 {
		add(132, "")
	}
	log := s.tenants["a"]
	if got, _ := capSequences(t, s, store.EventFilter{Limit: 10}); got != "9 10 11" || len(log.keys) != 0 {
		t.Fatalf("after rollback: %q, keys %v", got, log.keys)
	}
	if want := 3 * (len(log.items[log.head].packed) + eventOverhead); log.bytes != want {
		t.Fatalf("accounted %d bytes, want %d", log.bytes, want)
	}
}
