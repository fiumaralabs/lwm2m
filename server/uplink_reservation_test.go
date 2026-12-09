package server

import (
	"errors"
	"testing"
	"time"
)

type reservationStore struct {
	Store
	fail     bool
	reserved time.Time
}

func (s *reservationStore) ReserveUplinkTime(t time.Time) (time.Time, error) {
	if s.fail {
		return s.reserved, errors.New("reservation failed")
	}
	if t.After(s.reserved) {
		s.reserved = t
	}
	return s.reserved, nil
}
func TestUplinkReservationDegradedCap(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	store := &reservationStore{Store: NewMemoryStore()}
	s := New(Config{Store: store, Now: func() time.Time { return now }})
	defer s.Close()
	first, done := s.beginUplink()
	done()
	if !store.reserved.After(first) {
		t.Fatalf("reservation %v must be after accepted %v", store.reserved, first)
	}
	limit := store.reserved
	store.fail = true
	now = limit.Add(time.Hour)
	at, finish := s.beginUplink()
	finish()
	if !at.Equal(limit) {
		t.Fatalf("degraded timestamp = %v, want %v", at, limit)
	}
	if got := s.LowWatermark(); got.After(limit) {
		t.Fatalf("watermark %v exceeds reservation %v", got, limit)
	}
}
