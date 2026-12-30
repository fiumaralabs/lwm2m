package fota

import (
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/apiv1"
)

func TestDeliveryMeterContract(t *testing.T) {
	for _, tc := range []struct {
		name     string
		requests []struct {
			path, peer string
			start, end int64
			advance    time.Duration
		}
		wantA, wantB int64
	}{
		{name: "first block retransmitted", requests: []struct {
			path, peer string
			start, end int64
			advance    time.Duration
		}{{"/fw/a", "host:1", 0, 16, 0}, {"/fw/a", "host:1", 0, 16, 0}}, wantA: 16},
		{name: "first block smaller retransmission", requests: []struct {
			path, peer string
			start, end int64
			advance    time.Duration
		}{{"/fw/a", "host:1", 0, 32, 0}, {"/fw/a", "host:1", 0, 16, 0}}, wantA: 32},
		{name: "complete transfer", requests: []struct {
			path, peer string
			start, end int64
			advance    time.Duration
		}{{"/fw/a", "host:1", 0, 16, 0}, {"/fw/a", "host:1", 16, 32, 0}, {"/fw/a", "host:1", 32, 37, 0}}, wantA: 37},
		{name: "overlapping ranges bridge gaps", requests: []struct {
			path, peer string
			start, end int64
			advance    time.Duration
		}{{"/fw/a", "host:1", 16, 24, 0}, {"/fw/a", "host:1", 32, 40, 0}, {"/fw/a", "host:1", 20, 36, 0}, {"/fw/a", "host:1", 18, 38, 0}, {"/fw/a", "host:1", 8, 20, 0}}, wantA: 32},
		{name: "zero after complete remains ambiguous", requests: []struct {
			path, peer string
			start, end int64
			advance    time.Duration
		}{{"/fw/a", "host:1", 0, 16, 0}, {"/fw/a", "host:1", 16, 32, 0}, {"/fw/a", "host:1", 32, 37, 0}, {"/fw/a", "host:1", 0, 16, 0}}, wantA: 37},
		{name: "late zero retransmission", requests: []struct {
			path, peer string
			start, end int64
			advance    time.Duration
		}{{"/fw/a", "host:1", 0, 16, 0}, {"/fw/a", "host:1", 16, 32, 0}, {"/fw/a", "host:1", 0, 16, 0}}, wantA: 32},
		{name: "zero after expiry starts a new window", requests: []struct {
			path, peer string
			start, end int64
			advance    time.Duration
		}{{"/fw/a", "host:1", 0, 16, 0}, {"/fw/a", "host:1", 16, 32, 0}, {"/fw/a", "host:1", 0, 16, 10 * time.Minute}}, wantA: 48},
		{name: "tenant and port isolation", requests: []struct {
			path, peer string
			start, end int64
			advance    time.Duration
		}{{"/fw/a", "host:1", 0, 16, 0}, {"/fw/a", "host:2", 0, 16, 0}, {"/fw/b", "host:1", 0, 16, 0}}, wantA: 32, wantB: 16},
		{name: "expired mid-file", requests: []struct {
			path, peer string
			start, end int64
			advance    time.Duration
		}{{"/fw/a", "host:1", 0, 16, 0}, {"/fw/a", "host:1", 32, 37, 11 * time.Minute}}, wantA: 21},
		{name: "unowned", requests: []struct {
			path, peer string
			start, end int64
			advance    time.Duration
		}{{"/fw/missing", "host:1", 0, 16, 0}}, wantA: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := apiv1.NewMemoryFirmwareStore()
			_ = store.Create("a", apiv1.Firmware{ID: "a"})
			_ = store.Create("b", apiv1.Firmware{ID: "b"})
			now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			totals := map[string]int64{}
			meter := newDeliveryMeter(store, func(tenant, day string, n int64) {
				if day != "2026-01-01" {
					t.Fatalf("date %s", day)
				}
				totals[tenant] += n
			}, func() time.Time { return now }, 10*time.Minute)
			for _, r := range tc.requests {
				now = now.Add(r.advance)
				if err := meter.record(r.path, r.peer, r.start, r.end); err != nil {
					t.Fatal(err)
				}
			}
			if totals["a"] != tc.wantA || totals["b"] != tc.wantB {
				t.Fatalf("got a=%d b=%d, want a=%d b=%d", totals["a"], totals["b"], tc.wantA, tc.wantB)
			}
		})
	}
}
