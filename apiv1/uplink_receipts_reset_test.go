package apiv1

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/admission"
)

func TestUplinkReceiptsDetectRetentionGap(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	s, err := admission.OpenSQLiteBindingStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	if err := s.GrandfatherIdentities(ctx, "default", []string{"id"}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if _, err := s.RecordCompletedUplink(ctx, "default", "id", "", "send", time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	h := New(Options{Keys: deviceKeys(), UplinkReceipts: s})
	first := deviceRequest(h, "GET", "/v1/uplink-receipts?limit=1", "")
	var page struct {
		Next string `json:"nextCursor"`
	}
	if first.Code != 200 || json.Unmarshal(first.Body.Bytes(), &page) != nil || page.Next == "" {
		t.Fatalf("first page: %d %s", first.Code, first.Body.String())
	}
	if err := s.SetUplinkRetentionFloor(ctx, "default", 2); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = admission.OpenSQLiteBindingStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	h = New(Options{Keys: deviceKeys(), UplinkReceipts: s})
	gap := deviceRequest(h, "GET", "/v1/uplink-receipts?cursor="+page.Next, "")
	var problem struct {
		Code string `json:"code"`
	}
	if gap.Code != 409 || json.Unmarshal(gap.Body.Bytes(), &problem) != nil || problem.Code != "cursor_gap" {
		t.Fatalf("expected cursor_gap, got %d %s", gap.Code, gap.Body.String())
	}
}

func TestUplinkReceiptsCursorSurvivesRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	s, err := admission.OpenSQLiteBindingStore(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := s.GrandfatherIdentities(ctx, "default", []string{"id"}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if _, err := s.RecordCompletedUplink(ctx, "default", "id", "", "send", time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	first := deviceRequest(New(Options{Keys: deviceKeys(), UplinkReceipts: s}), "GET", "/v1/uplink-receipts?limit=1", "")
	var page struct {
		Next  string `json:"nextCursor"`
		Epoch string `json:"streamEpoch"`
		Floor int64  `json:"retentionFloor"`
	}
	if first.Code != 200 || json.Unmarshal(first.Body.Bytes(), &page) != nil || page.Next == "" || page.Epoch == "" {
		t.Fatalf("first page: %d %s", first.Code, first.Body.String())
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = admission.OpenSQLiteBindingStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	second := deviceRequest(New(Options{Keys: deviceKeys(), UplinkReceipts: s}), "GET", "/v1/uplink-receipts?limit=1&cursor="+page.Next, "")
	var got struct {
		Items []admission.UplinkReceipt `json:"items"`
		Epoch string                    `json:"streamEpoch"`
		Floor int64                     `json:"retentionFloor"`
	}
	if second.Code != 200 || json.Unmarshal(second.Body.Bytes(), &got) != nil || len(got.Items) != 1 || got.Epoch != page.Epoch || got.Floor != page.Floor {
		t.Fatalf("restart page: %d %s", second.Code, second.Body.String())
	}
}

type floorAdvanceDuringQuery struct{ *admission.SQLiteBindingStore }

func (s floorAdvanceDuringQuery) UplinkCursorKnown(ctx context.Context, tenant string, after int64) (bool, error) {
	if err := s.SetUplinkRetentionFloor(ctx, tenant, after+1); err != nil {
		return false, err
	}
	return s.SQLiteBindingStore.UplinkCursorKnown(ctx, tenant, after)
}

func TestUplinkReceiptsConcurrentFloorAdvance(t *testing.T) {
	s, err := admission.OpenSQLiteBindingStore(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	if err := s.GrandfatherIdentities(ctx, "default", []string{"id"}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if _, err := s.RecordCompletedUplink(ctx, "default", "id", "", "send", time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	first := deviceRequest(New(Options{Keys: deviceKeys(), UplinkReceipts: s}), "GET", "/v1/uplink-receipts?limit=1", "")
	var page struct {
		Next string `json:"nextCursor"`
	}
	if first.Code != 200 || json.Unmarshal(first.Body.Bytes(), &page) != nil || page.Next == "" {
		t.Fatalf("first page: %d %s", first.Code, first.Body.String())
	}
	got := deviceRequest(New(Options{Keys: deviceKeys(), UplinkReceipts: floorAdvanceDuringQuery{s}}), "GET", "/v1/uplink-receipts?cursor="+page.Next, "")
	if got.Code != 409 {
		t.Fatalf("expected gap after floor advance, got %d %s", got.Code, got.Body.String())
	}
}

func TestUplinkReceiptsRejectUnknownCursor(t *testing.T) {
	s, err := admission.OpenSQLiteBindingStore(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	h := New(Options{Keys: deviceKeys(), UplinkReceipts: s})
	first := deviceRequest(h, "GET", "/v1/uplink-receipts", "")
	var page struct {
		Next string `json:"nextCursor"`
	}
	if err := json.Unmarshal(first.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	b, err := base64.RawURLEncoding.DecodeString(page.Next)
	if err != nil {
		t.Fatal(err)
	}
	var cursor uplinkCursor
	if err := json.Unmarshal(b, &cursor); err != nil {
		t.Fatal(err)
	}
	cursor.After = 9999
	b, err = json.Marshal(cursor)
	if err != nil {
		t.Fatal(err)
	}
	got := deviceRequest(h, "GET", "/v1/uplink-receipts?cursor="+base64.RawURLEncoding.EncodeToString(b), "")
	var problem struct {
		Code string `json:"code"`
	}
	if got.Code != 409 || json.Unmarshal(got.Body.Bytes(), &problem) != nil || problem.Code != "cursor_reset" {
		t.Fatalf("expected cursor_reset for unknown cursor, got %d %s", got.Code, got.Body.String())
	}
}

func TestUplinkReceiptsDetectStoreReset(t *testing.T) {
	open := func() *admission.SQLiteBindingStore {
		s, err := admission.OpenSQLiteBindingStore(filepath.Join(t.TempDir(), "db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		return s
	}
	get := func(s *admission.SQLiteBindingStore, cursor string) *httptest.ResponseRecorder {
		h := New(Options{Keys: deviceKeys(), UplinkReceipts: s})
		return deviceRequest(h, "GET", "/v1/uplink-receipts"+cursor, "")
	}
	first := get(open(), "")
	var page struct {
		Next string `json:"nextCursor"`
	}
	if first.Code != 200 || json.Unmarshal(first.Body.Bytes(), &page) != nil || page.Next == "" {
		t.Fatalf("first page: %d %s", first.Code, first.Body.String())
	}
	reset := get(open(), "?cursor="+page.Next)
	var problem struct {
		Code string `json:"code"`
	}
	if reset.Code != 409 || json.Unmarshal(reset.Body.Bytes(), &problem) != nil || problem.Code != "cursor_reset" {
		t.Fatalf("expected cursor_reset, got %d %s", reset.Code, reset.Body.String())
	}
}
