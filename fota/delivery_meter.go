package fota

import (
	"sync"
	"time"

	"github.com/fiumaralabs/lwm2m/internal/firmwareowner"
)

type deliveryKey struct{ tenant, path, peer string }
type deliveryRange struct{ start, end int64 }
type deliveryProgress struct {
	touched time.Time
	ranges  []deliveryRange
}
type deliveryMeter struct {
	mu       sync.Mutex
	owners   any
	add      func(string, string, int64)
	now      func() time.Time
	idle     time.Duration
	progress map[deliveryKey]deliveryProgress
}

// Ranges are counted once per peer, path and tenant within an idle window.
// A restart during that window is indistinguishable from retransmission and
// can be undercounted. Expiry or a process restart begins a new window.
func newDeliveryMeter(owners any, add func(string, string, int64), now func() time.Time, idle time.Duration) *deliveryMeter {
	return &deliveryMeter{owners: owners, add: add, now: now, idle: idle, progress: make(map[deliveryKey]deliveryProgress)}
}

// record counts a delivered range.
// An error means the owner could not be read and nothing was counted.
func (m *deliveryMeter) record(path, peer string, start, end int64) error {
	tenant, ok, err := firmwareowner.LookupChecked(m.owners, path)
	if err != nil {
		return err
	}
	if !ok || end <= start {
		return nil
	}
	now := m.now()
	key := deliveryKey{tenant, path, peer}
	m.mu.Lock()
	defer m.mu.Unlock()
	for k, p := range m.progress {
		if now.Sub(p.touched) >= m.idle {
			delete(m.progress, k)
		}
	}
	p := m.progress[key]
	n := end - start
	merged := deliveryRange{start, end}
	ranges := make([]deliveryRange, 0, len(p.ranges)+1)
	inserted := false
	for _, r := range p.ranges {
		overlap := min(end, r.end) - max(start, r.start)
		if overlap > 0 {
			n -= overlap
		}
		if r.end < merged.start {
			ranges = append(ranges, r)
		} else if merged.end < r.start {
			if !inserted {
				ranges = append(ranges, merged)
				inserted = true
			}
			ranges = append(ranges, r)
		} else {
			merged.start = min(merged.start, r.start)
			merged.end = max(merged.end, r.end)
		}
	}
	if !inserted {
		ranges = append(ranges, merged)
	}
	p.ranges = ranges

	p.touched = now
	m.progress[key] = p
	if n > 0 {
		m.add(tenant, now.UTC().Format(time.DateOnly), n)
	}
	return nil
}
