package sqlite_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/store/sqlite"
)

func TestUplinkWatermarkSurvivesRestartAndNeverRegresses(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "db")
	s, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := s.AdvanceUplinkWatermark(ctx, start); err != nil {
		t.Fatal(err)
	}
	if err := s.AdvanceUplinkWatermark(ctx, start.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := s.AdvanceUplinkWatermark(ctx, start.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	gotStart, gotWatermark, err := s.UplinkWatermark(ctx)
	if err != nil || !gotStart.Equal(start) || !gotWatermark.Equal(start.Add(time.Hour)) {
		t.Fatalf("got start %v watermark %v err %v", gotStart, gotWatermark, err)
	}
}
