package fota

import (
	"sync"
	"time"

	"github.com/fiumaralabs/lwm2m/internal/firmwareowner"
)

type deliveryKey struct{ tenant, path, peer string }
type deliveryRange struct{ start, end int64 }
type deliveryProgress struct {
	end, firstEnd int64
	touched       time.Time
	ranges        []deliveryRange
}
type deliveryMeter struct {
	mu       sync.Mutex
	owners   any
	add      func(string, string, int64)
	now      func() time.Time
	idle     time.Duration
	progress map[deliveryKey]deliveryProgress
}

// Retransmissions are deduplicated only within the idle timeout. After expiry
// or a process restart, a request starts a new transfer at its current offset.
func newDeliveryMeter(owners any, add func(string, string, int64), now func() time.Time, idle time.Duration) *deliveryMeter {
	return &deliveryMeter{owners: owners, add: add, now: now, idle: idle, progress: make(map[deliveryKey]deliveryProgress)}
}

func (m *deliveryMeter) record(path, peer string, start, end int64) {
	tenant, ok := firmwareowner.Lookup(m.owners, path)
	if !ok || end <= start {
		return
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
	p, exists := m.progress[key]
	if !exists || (start == 0 && p.end > p.firstEnd) {
		p = deliveryProgress{end: start}
	}
	if start == 0 && p.end <= p.firstEnd {
		p.firstEnd = max(p.firstEnd, end)
	}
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
	p.end = max(p.end, end)
	p.touched = now
	m.progress[key] = p
	if n > 0 {
		m.add(tenant, now.UTC().Format(time.DateOnly), n)
	}
}
