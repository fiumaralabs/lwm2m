package apiv1

import (
	"path/filepath"
	"testing"

	"github.com/fiumaralabs/lwm2m/admission"
)

func TestUplinkReceiptCoverageEndpointExists(t *testing.T) {
	s, err := admission.OpenSQLiteBindingStore(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	h := New(Options{Keys: deviceKeys(), UplinkReceipts: s})
	w := deviceRequest(h, "GET", "/v1/uplink-receipt-coverage?from=2026-01-01T00:00:00Z&to=2026-01-02T00:00:00Z", "")
	if w.Code != 200 {
		t.Fatalf("coverage unavailable: %d %s", w.Code, w.Body.String())
	}
}
