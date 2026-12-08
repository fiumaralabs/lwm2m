package main

import (
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/server"
)

func TestReceiptWatermarkClockRollbackCannotRegress(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	s := server.New(server.Config{Now: func() time.Time { return now }})
	defer s.Close()
	previous := s.LowWatermark()
	now = now.Add(-time.Hour)
	if current := s.LowWatermark(); current.Before(previous) {
		t.Fatalf("low watermark regressed from %s to %s; a monotonic durable watermark can falsely cover later accepted uplinks", previous, current)
	}
}
