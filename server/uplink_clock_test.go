package server

import (
	"testing"
	"time"
)

func TestUplinkClockClamp(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	s := New(Config{Now: func() time.Time { return now }})
	defer s.Close()
	previous := s.LowWatermark()
	now = now.Add(-time.Hour)
	at, finish := s.beginUplink()
	defer finish()
	if at.Before(previous) {
		t.Fatalf("receipt %v before previous watermark %v", at, previous)
	}
	if w := s.LowWatermark(); w.Before(previous) {
		t.Fatalf("watermark %v before %v", w, previous)
	}
	now = previous.Add(time.Hour)
	second, finishSecond := s.beginUplink()
	defer finishSecond()
	if !second.Equal(now) || !s.LowWatermark().Equal(at) {
		t.Fatalf("second receipt %v, watermark %v, oldest %v", second, s.LowWatermark(), at)
	}
}
