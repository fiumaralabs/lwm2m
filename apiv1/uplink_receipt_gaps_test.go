package apiv1

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/admission"
)

func TestUplinkReceiptGapsTenantAndWindow(t *testing.T) {
	s, err := admission.OpenSQLiteBindingStore(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, g := range []struct {
		tenant string
		offset time.Duration
		reason string
	}{{"default", 0, "included"}, {"other", 0, "other"}, {"default", 2 * time.Hour, "outside"}} {
		if err := s.RecordReceiptGap(context.Background(), g.tenant, start.Add(g.offset), start.Add(g.offset+time.Minute), g.reason); err != nil {
			t.Fatal(err)
		}
	}
	h := New(Options{Keys: deviceKeys(), UplinkReceipts: s})
	w := deviceRequest(h, "GET", "/v1/uplink-receipt-gaps?from=2026-01-01T00:01:00Z&to=2026-01-01T01:00:00Z", "")
	var body struct {
		Items []struct {
			From   time.Time `json:"from"`
			To     time.Time `json:"to"`
			Reason string    `json:"reason"`
		} `json:"items"`
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &body) != nil || len(body.Items) != 1 || body.Items[0].Reason != "included" || !body.Items[0].From.Equal(start) || !body.Items[0].To.Equal(start.Add(time.Minute)) {
		t.Fatalf("response %d %s", w.Code, w.Body.String())
	}
}

func TestUplinkReceiptGapsValidationAndAccess(t *testing.T) {
	s, err := admission.OpenSQLiteBindingStore(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	path := "/v1/uplink-receipt-gaps"
	valid := "?from=2026-01-01T00:00:00Z&to=2026-01-02T00:00:00Z"
	h := New(Options{Keys: deviceKeys(), UplinkReceipts: s})
	for _, query := range []string{
		"", "?from=bad&to=bad", "?from=2026-01-02T00:00:00Z&to=2026-01-01T00:00:00Z",
		"?from=2026-01-01T00:00:00Z&to=2026-02-02T00:00:00Z",
		valid + "&extra=1", valid + "&from=2026-01-01T00:00:00Z", valid + "&bad=%xx",
		"?from=1500-01-01T00:00:00Z&to=1500-01-01T00:00:00Z",
	} {
		w := deviceRequest(h, "GET", path+query, "")
		if w.Code != 400 || w.Header().Get("Content-Type") != "application/problem+json" {
			t.Errorf("query %q: %d %s", query, w.Code, w.Body.String())
		}
	}
	w := deviceRequest(h, "GET", path+valid, "")
	if w.Code != 200 || w.Body.String() != "{\"items\":[]}\n" {
		t.Fatalf("empty: %d %s", w.Code, w.Body.String())
	}
	w = deviceRequest(New(Options{Keys: deviceKeys()}), "GET", path+valid, "")
	if w.Code != 404 || w.Header().Get("Content-Type") != "application/problem+json" {
		t.Fatalf("disabled: %d %s", w.Code, w.Body.String())
	}
	keys := deviceKeys()
	entry := keys.entries["test"]
	entry.scopes = ",devices:write,"
	keys.entries["test"] = entry
	w = deviceRequest(New(Options{Keys: keys, UplinkReceipts: s}), "GET", path+valid, "")
	if w.Code != 403 || w.Header().Get("Content-Type") != "application/problem+json" {
		t.Fatalf("scope: %d %s", w.Code, w.Body.String())
	}
}
