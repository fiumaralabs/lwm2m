package apiv1

import (
	"sync"
	"time"
)

type firmwareDeliveryUsage struct {
	mu     sync.Mutex
	totals map[string]map[string]int64
}

func (u *firmwareDeliveryUsage) add(tenant string, n int64) {
	if n <= 0 {
		return
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.totals == nil {
		u.totals = make(map[string]map[string]int64)
	}
	if u.totals[tenant] == nil {
		u.totals[tenant] = make(map[string]int64)
	}
	u.totals[tenant][time.Now().UTC().Format(time.DateOnly)] += n
}

func (u *firmwareDeliveryUsage) snapshot(tenant string) map[string]int64 {
	u.mu.Lock()
	defer u.mu.Unlock()
	result := make(map[string]int64, len(u.totals[tenant]))
	for date, n := range u.totals[tenant] {
		result[date] = n
	}
	return result
}
