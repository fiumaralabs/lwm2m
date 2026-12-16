package apiv1

import (
	"sync"
	"time"
)

type firmwareDeliveryUsage struct {
	lifecycle  sync.RWMutex
	generation map[string]uint64
	mu         sync.Mutex
	totals     map[string]map[string]int64
	store      FirmwareDeliveryStore
}

// FirmwareDeliveryStore persists daily HTTP firmware delivery totals.
type FirmwareDeliveryStore interface {
	AddFirmwareDelivery(tenant, date string, bytes int64)
	FirmwareDelivery(tenant string) map[string]int64
	DeleteFirmwareDelivery(tenant string)
}

func (u *firmwareDeliveryUsage) clear(tenant string) {
	if u.generation == nil {
		u.generation = make(map[string]uint64)
	}
	u.generation[tenant]++
	if u.store != nil {
		u.store.DeleteFirmwareDelivery(tenant)
		return
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	delete(u.totals, tenant)
}

func (u *firmwareDeliveryUsage) add(tenant string, n int64) {
	if n <= 0 {
		return
	}
	if u.store != nil {
		u.store.AddFirmwareDelivery(tenant, time.Now().UTC().Format(time.DateOnly), n)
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
	if u.store != nil {
		return u.store.FirmwareDelivery(tenant)
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	result := make(map[string]int64, len(u.totals[tenant]))
	for date, n := range u.totals[tenant] {
		result[date] = n
	}
	return result
}
