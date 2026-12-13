package memory

import (
	"context"
	"testing"
	"time"
)

func TestPendingUplinkPrunesExpiredEntries(t *testing.T) {
	s := &Devices{}
	ctx := context.Background()
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if _, err := s.PendingUplink(ctx, "t", "old", "x", at); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PendingUplink(ctx, "t", "new", "x", at.Add(247*time.Second)); err != nil {
		t.Fatal(err)
	}
	if len(s.pendingUplinks) != 1 {
		t.Fatalf("got %d entries, want 1", len(s.pendingUplinks))
	}
}
