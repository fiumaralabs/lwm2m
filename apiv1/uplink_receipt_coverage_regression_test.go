package apiv1

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/admission"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store/memory"
)

func TestUplinkReceiptCoverageWithoutServerFailsClosed(t *testing.T) {
	ctx := context.Background()
	s, err := admission.OpenSQLiteBindingStore(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	wm := &memory.UplinkWatermark{}
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := wm.AdvanceUplinkWatermark(ctx, start); err != nil {
		t.Fatal(err)
	}
	if err := wm.AdvanceUplinkWatermark(ctx, start.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	h := New(Options{Keys: deviceKeys(), UplinkReceipts: s, UplinkWatermark: wm})
	w := deviceRequest(h, "GET", "/v1/uplink-receipt-coverage?from=2026-01-01T00:00:00Z&to=2026-01-01T00:01:00Z", "")
	var body struct {
		Complete bool   `json:"complete"`
		Reason   string `json:"reason"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || w.Code != 200 || body.Complete || body.Reason != "watermark_not_reached" {
		t.Fatalf("coverage without server: %d %s", w.Code, w.Body.String())
	}
}

func TestUplinkReceiptCoverageEndpointExists(t *testing.T) {
	s, err := admission.OpenSQLiteBindingStore(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	h := New(Options{Keys: deviceKeys(), UplinkReceipts: s, UplinkWatermark: &memory.UplinkWatermark{}})
	w := deviceRequest(h, "GET", "/v1/uplink-receipt-coverage?from=2026-01-01T00:00:00Z&to=2026-01-02T00:00:00Z", "")
	if w.Code != 200 {
		t.Fatalf("coverage unavailable: %d %s", w.Code, w.Body.String())
	}
}

func TestUplinkReceiptCoverageWaitsForDedupFinality(t *testing.T) {
	ctx := context.Background()
	s, err := admission.OpenSQLiteBindingStore(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	wm := &memory.UplinkWatermark{}
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	end := start.Add(time.Minute)
	if err := wm.AdvanceUplinkWatermark(ctx, start); err != nil {
		t.Fatal(err)
	}
	if err := wm.AdvanceUplinkWatermark(ctx, end.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	srv := server.New(server.Config{})
	defer srv.Close()
	h := New(Options{Keys: deviceKeys(), UplinkReceipts: s, UplinkWatermark: wm, Server: srv})
	path := fmt.Sprintf("/v1/uplink-receipt-coverage?from=%s&to=%s", start.Format(time.RFC3339Nano), end.Format(time.RFC3339Nano))
	check := func(complete bool, reason string) {
		t.Helper()
		w := deviceRequest(h, "GET", path, "")
		var body struct {
			Complete bool   `json:"complete"`
			Reason   string `json:"reason"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || w.Code != 200 || body.Complete != complete || body.Reason != reason {
			t.Fatalf("coverage: %d %s", w.Code, w.Body.String())
		}
	}
	check(false, "watermark_not_reached")
	if err := wm.AdvanceUplinkWatermark(ctx, end.Add(247*time.Second)); err != nil {
		t.Fatal(err)
	}
	check(true, "")
}

func TestUplinkReceiptCoverageBoundsAndTenant(t *testing.T) {
	ctx := context.Background()
	s, err := admission.OpenSQLiteBindingStore(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	wm := &memory.UplinkWatermark{}
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := wm.AdvanceUplinkWatermark(ctx, start); err != nil {
		t.Fatal(err)
	}
	if err := wm.AdvanceUplinkWatermark(ctx, start.Add(time.Hour+admission.ReceiptDedupWindow)); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordReceiptGap(ctx, "default", start.Add(30*time.Minute), start.Add(30*time.Minute), "lost"); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordReceiptGap(ctx, "other", start.Add(10*time.Minute), start.Add(10*time.Minute), "other"); err != nil {
		t.Fatal(err)
	}
	srv := server.New(server.Config{})
	defer srv.Close()
	h := New(Options{Keys: deviceKeys(), UplinkReceipts: s, UplinkWatermark: wm, Server: srv})
	for _, tc := range []struct {
		from, to time.Duration
		complete bool
		reason   string
	}{
		{-time.Second, time.Minute, false, "before_coverage_start"},
		{0, 2 * time.Hour, false, "watermark_not_reached"},
		{0, 30 * time.Minute, true, ""},
		{0, 31 * time.Minute, false, "receipt_gap"},
		{30 * time.Minute, 31 * time.Minute, false, "receipt_gap"},
		{31 * time.Minute, time.Hour, true, ""},
	} {
		path := fmt.Sprintf("/v1/uplink-receipt-coverage?from=%s&to=%s", start.Add(tc.from).Format(time.RFC3339Nano), start.Add(tc.to).Format(time.RFC3339Nano))
		w := deviceRequest(h, "GET", path, "")
		var body struct {
			Complete bool   `json:"complete"`
			Reason   string `json:"reason"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || w.Code != 200 || body.Complete != tc.complete || body.Reason != tc.reason {
			t.Errorf("%s: %d %s", path, w.Code, w.Body.String())
		}
	}
}
