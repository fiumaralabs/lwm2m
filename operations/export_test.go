package operations

// SessionCount exposes ownership bookkeeping only to external regression tests.
func SessionCount(e *Executor) int {
	e.mu.Lock()
	var devices []*device
	for _, d := range e.devices {
		devices = append(devices, d)
	}
	e.mu.Unlock()
	n := 0
	for _, d := range devices {
		d.mu.Lock()
		n += len(d.sessions)
		d.mu.Unlock()
	}
	return n
}
