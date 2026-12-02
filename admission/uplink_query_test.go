package admission

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestListUplinkReceiptsTenantAndOrder(t *testing.T) {
	ctx := context.Background()
	s, err := OpenSQLiteBindingStore(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, tenant := range []string{"a", "b"} {
		if err := s.GrandfatherIdentities(ctx, tenant, []string{"id"}); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Unix(1700000000, 0)
	for _, item := range []struct{ tenant, op string }{{"a", "send"}, {"b", "send"}, {"a", "notify"}, {"a", "send"}} {
		if _, err := s.RecordCompletedUplink(ctx, item.tenant, "id", "", item.op, now); err != nil {
			t.Fatal(err)
		}
	}
	first, err := s.ListUplinkReceipts(ctx, "a", 0, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(first) != 2 || first[0].Operation != "send" || first[1].Operation != "notify" || first[0].ID >= first[1].ID {
		t.Fatalf("first page: %+v", first)
	}
	second, err := s.ListUplinkReceipts(ctx, "a", first[1].ID, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(second) != 1 || second[0].Operation != "send" || second[0].ID <= first[1].ID {
		t.Fatalf("second page: %+v", second)
	}
	other, err := s.ListUplinkReceipts(ctx, "b", 0, 10)
	if err != nil || len(other) != 1 || other[0].Operation != "send" {
		t.Fatalf("other tenant: %+v %v", other, err)
	}
	if !first[0].AcceptedAt.Equal(now) || first[0].IdentityID != "id" || first[0].Kind != "effect_completed" {
		t.Fatalf("receipt fields: %+v", first[0])
	}
	for _, query := range []struct {
		tenant string
		after  int64
		limit  int
	}{{"", 0, 1}, {"a", -1, 1}, {"a", 0, 0}, {"a", 0, 1001}} {
		if _, err := s.ListUplinkReceipts(ctx, query.tenant, query.after, query.limit); err == nil {
			t.Fatalf("accepted invalid query: %+v", query)
		}
	}
}
