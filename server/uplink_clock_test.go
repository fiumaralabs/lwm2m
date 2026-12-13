package server

import (
	"testing"
	"time"
	"unsafe"
)

// rollbackWall simulates an OS wall-clock correction without altering the
// monotonic reading. Go provides no public API to construct such a Time.
func rollbackWall(t time.Time) time.Time {
	wall := (*uint64)(unsafe.Pointer(&t))
	*wall -= uint64(3600) << 30
	return t
}

func TestUplinkClockClampMonotonicWallRollback(t *testing.T) {
	first := time.Now()
	backward := rollbackWall(first.Add(time.Second))
	if backward.UnixNano() >= first.UnixNano() || backward.Before(first) || first == first.Round(0) {
		t.Fatal("fixture must have a backward wall time and advancing monotonic reading")
	}
	now := first
	s := New(Config{Now: func() time.Time { return now }})
	defer s.Close()
	previous := s.LowWatermark()
	now = backward
	at, finish := s.beginUplink()
	defer finish()
	if at.UnixNano() != previous.UnixNano() {
		t.Fatalf("receipt wall time %v, want floor %v", at, previous)
	}
	if got := s.LowWatermark(); got.UnixNano() != previous.UnixNano() {
		t.Fatalf("watermark wall time %v, want floor %v", got, previous)
	}
}

func TestUplinkClockSeedStripsMonotonic(t *testing.T) {
	floor := time.Now().Add(time.Hour)
	s := New(Config{UplinkClockFloor: floor, Now: time.Now})
	defer s.Close()
	got := s.LowWatermark()
	if got.UnixNano() != floor.UnixNano() || got != got.Round(0) {
		t.Fatalf("watermark %v must be the wall-only floor %v", got, floor.Round(0))
	}
}

func TestReceiptLowWatermarkPinsPotentialUpgrade(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	s := New(Config{Now: func() time.Time { return now }})
	defer s.Close()
	at, finish := s.beginUplink()
	defer finish()
	watermark, ok := any(s).(interface{ ReceiptLowWatermark(time.Duration) time.Time })
	if !ok {
		t.Fatal("receipt-aware watermark unavailable")
	}
	if got := watermark.ReceiptLowWatermark(247 * time.Second); !got.Equal(at.Add(-247 * time.Second)) {
		t.Fatalf("receipt watermark %v, want earliest upgrade %v", got, at.Add(-247*time.Second))
	}
}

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
