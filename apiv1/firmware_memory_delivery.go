package apiv1

func (s *memoryFirmwareStore) AddFirmwareDelivery(tenant, day string, bytes int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.delivery == nil {
		s.delivery = make(map[string]map[string]int64)
	}
	if s.delivery[tenant] == nil {
		s.delivery[tenant] = make(map[string]int64)
	}
	s.delivery[tenant][day] += bytes
}

func (s *memoryFirmwareStore) FirmwareDelivery(tenant string) map[string]int64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	result := make(map[string]int64, len(s.delivery[tenant]))
	for day, bytes := range s.delivery[tenant] {
		result[day] = bytes
	}
	return result
}

func (s *memoryFirmwareStore) DeleteFirmwareDelivery(tenant string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.delivery, tenant)
}
