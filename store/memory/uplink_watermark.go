package memory

import (
	"context"
	"sync"
	"time"
)

// UplinkWatermark is a process-local receipt coverage watermark.
type UplinkWatermark struct {
	mu               sync.Mutex
	start, watermark time.Time
}

func (s *UplinkWatermark) UplinkWatermark(ctx context.Context) (time.Time, time.Time, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return time.Time{}, time.Time{}, err
	}
	return s.start, s.watermark, nil
}

func (s *UplinkWatermark) AdvanceUplinkWatermark(ctx context.Context, at time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.start.IsZero() {
		s.start = at
	}
	if at.After(s.watermark) {
		s.watermark = at
	}
	return nil
}
