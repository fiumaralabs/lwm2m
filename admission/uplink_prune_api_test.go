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

func TestPruneUplinkReceiptsSignalsCursorGap(t *testing.T) {
	ctx := context.Background()
	s, err := admission.OpenSQLiteBindingStore(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.GrandfatherIdentities(ctx, "default", []string{"id"}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if _, err := s.RecordCompletedUplink(ctx, "default", "id", "", "send", time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	sum := sha256.Sum256([]byte("lwm_test_secret"))
	keys, err := apiv1.LoadKeys(strings.NewReader(fmt.Sprintf("key_test sha256:%x devices:read\n", sum)))
	if err != nil {
		t.Fatal(err)
	}
	h := apiv1.New(apiv1.Options{Keys: keys, UplinkReceipts: s})
	request := func(path string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", path, nil)
		r.Header.Set("Authorization", "Bearer lwm_test_secret")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	first := request("/v1/uplink-receipts?limit=1")
	var page struct {
		Next string `json:"nextCursor"`
	}
	if first.Code != 200 || json.Unmarshal(first.Body.Bytes(), &page) != nil || page.Next == "" {
		t.Fatalf("page: %d %s", first.Code, first.Body.String())
	}
	if _, _, err := s.PruneUplinkReceipts(ctx, "default", 3); err != nil {
		t.Fatal(err)
	}
	gap := request("/v1/uplink-receipts?cursor=" + page.Next)
	var problem struct {
		Code string `json:"code"`
	}
	if gap.Code != 409 || json.Unmarshal(gap.Body.Bytes(), &problem) != nil || problem.Code != "cursor_gap" {
		t.Fatalf("gap: %d %s", gap.Code, gap.Body.String())
	}
}

func TestPruneUplinkReceiptsAPIBoundaries(t *testing.T) {
	ctx := context.Background()
	s, err := admission.OpenSQLiteBindingStore(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.GrandfatherIdentities(ctx, "default", []string{"id"}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if _, err := s.RecordCompletedUplink(ctx, "default", "id", "", "send", time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	sum := sha256.Sum256([]byte("lwm_test_secret"))
	keys, err := apiv1.LoadKeys(strings.NewReader(fmt.Sprintf("key_test sha256:%x devices:read\n", sum)))
	if err != nil {
		t.Fatal(err)
	}
	h := apiv1.New(apiv1.Options{Keys: keys, UplinkReceipts: s})
	read := func() (int, []admission.UplinkReceipt, string) {
		r := httptest.NewRequest("GET", "/v1/uplink-receipts", nil)
		r.Header.Set("Authorization", "Bearer lwm_test_secret")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		var page struct {
			Items []admission.UplinkReceipt `json:"items"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil {
			t.Fatal(err)
		}
		return w.Code, page.Items, w.Body.String()
	}
	if _, _, err := s.PruneUplinkReceipts(ctx, "default", 2); err != nil {
		t.Fatal(err)
	}
	code, items, body := read()
	if code != 200 || len(items) != 1 {
		t.Fatalf("retained boundary: %d %s", code, body)
	}
	if _, _, err := s.PruneUplinkReceipts(ctx, "default", 3); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RecordCompletedUplink(ctx, "default", "id", "", "send", time.Now()); err != nil {
		t.Fatal(err)
	}
	code, items, body = read()
	if code != 200 || len(items) != 1 {
		t.Fatalf("future boundary: %d %s", code, body)
	}
	if _, _, err := s.PruneUplinkReceipts(ctx, "default", 1000); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RecordCompletedUplink(ctx, "default", "id", "", "send", time.Now()); err != nil {
		t.Fatal(err)
	}
	code, items, body = read()
	if code != 200 || len(items) != 1 {
		t.Fatalf("future beyond allocated IDs: %d %s", code, body)
	}
}
