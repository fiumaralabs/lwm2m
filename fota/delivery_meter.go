package fota

import (
	"sync"
	"time"

	"github.com/fiumaralabs/lwm2m/internal/firmwareowner"
)

type deliveryKey struct{ tenant, path, peer string }
type deliveryProgress struct {
	end, firstEnd int64
	touched       time.Time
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
	n := max(int64(0), end-max(start, p.end))
	p.end = max(p.end, end)
	p.touched = now
	m.progress[key] = p
	if n > 0 {
		m.add(tenant, now.UTC().Format(time.DateOnly), n)
	}
}
