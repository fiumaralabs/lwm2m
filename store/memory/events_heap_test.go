package memory

import (
	"bytes"
	"encoding/json"
	"runtime"
	"testing"

	"github.com/fiumaralabs/lwm2m/store"
)

// A daemon that never reaches its time retention must still use bounded memory.
func TestEventHeapStaysBounded(t *testing.T) {
	if testing.Short() {
		t.Skip("appends 500k events")
	}
	heap := func() uint64 {
		runtime.GC()
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		return m.HeapAlloc
	}
	data := json.RawMessage(`{"x":"` + string(bytes.Repeat([]byte("a"), 700)) + `"}`)
	s := &Events{}
	before := heap()
	var last store.Event
	for i := range 500_000 {
		var err error
		if last, err = s.Append("a", "lwm2m.registration.updated", "device", data); err != nil {
			t.Fatal(err)
		}
		if (i+1)%100_000 == 0 {
			grown := int64(heap()) - int64(before)
			t.Logf("%d events: heap grew %d MiB", i+1, grown>>20)
			// The default byte cap is 64 MiB.
			if grown > 96<<20 {
				t.Fatalf("heap grew %d MiB after %d events", grown>>20, i+1)
			}
		}
	}
	got, _, err := s.List("a", store.EventFilter{Limit: 1, Newest: true})
	if err != nil || len(got) != 1 || got[0].ID != last.ID {
		t.Fatalf("newest event: %+v %v", got, err)
	}
	runtime.KeepAlive(s)
}
