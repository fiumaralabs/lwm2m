package admission_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/admission"
	"github.com/fiumaralabs/lwm2m/apiv1"
)

func TestReceiptUpgradeVisibleAfterCursor(t *testing.T) {
	ctx := context.Background()
	s, err := admission.OpenSQLiteBindingStore(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.GrandfatherIdentities(ctx, "default", []string{"id"}); err != nil {
		t.Fatal(err)
	}
	at := time.Unix(1700000000, 0).UTC()
	if _, err := s.RecordUplink(ctx, "default", "id", "peer:42", "send", at); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("lwm_test_secret"))
	keys, err := apiv1.LoadKeys(strings.NewReader(fmt.Sprintf("key_test sha256:%x devices:read\n", sum)))
	if err != nil {
		t.Fatal(err)
	}
	h := apiv1.New(apiv1.Options{Keys: keys, UplinkReceipts: s})
	type page struct {
		Items []admission.UplinkReceipt `json:"items"`
		Next  string                    `json:"nextCursor"`
	}
	read := func(path string) page {
		t.Helper()
		r := httptest.NewRequest("GET", path, nil)
		r.Header.Set("Authorization", "Bearer lwm_test_secret")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		var p page
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &p) != nil {
			t.Fatalf("page: %d %s", w.Code, w.Body.String())
		}
		return p
	}
	first := read("/v1/uplink-receipts")
	if len(first.Items) != 1 || first.Items[0].Kind != "existing_admission" || first.Next == "" {
		t.Fatalf("initial page: %+v", first)
	}
	if fresh, err := s.RecordCompletedUplink(ctx, "default", "id", "peer:42", "send", at.Add(time.Second)); err != nil || !fresh {
		t.Fatalf("upgrade: fresh=%v err=%v", fresh, err)
	}
	second := read("/v1/uplink-receipts?cursor=" + first.Next)
	if len(second.Items) != 1 || second.Items[0].Kind != "effect_completed" || !second.Items[0].AcceptedAt.Equal(at) {
		t.Fatalf("upgraded page: %+v", second)
	}
	if fresh, err := s.RecordCompletedUplink(ctx, "default", "id", "peer:42", "send", at.Add(2*time.Second)); err != nil || fresh {
		t.Fatalf("duplicate: fresh=%v err=%v", fresh, err)
	}
	third := read("/v1/uplink-receipts?cursor=" + second.Next)
	if len(third.Items) != 0 {
		t.Fatalf("duplicate page: %+v", third)
	}
}
