package admission

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestUplinkReceiptIDsNotReusedAfterDeletion(t *testing.T) {
	ctx := context.Background()
	s, err := OpenSQLiteBindingStore(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.GrandfatherIdentities(ctx, "a", []string{"id"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RecordCompletedUplink(ctx, "a", "id", "", "send", time.Now()); err != nil {
		t.Fatal(err)
	}
	first, err := s.ListUplinkReceipts(ctx, "a", 0, 10)
	if err != nil || len(first) != 1 {
		t.Fatalf("first: %+v %v", first, err)
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM admission_uplink_receipts`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RecordCompletedUplink(ctx, "a", "id", "", "send", time.Now()); err != nil {
		t.Fatal(err)
	}
	second, err := s.ListUplinkReceipts(ctx, "a", 0, 10)
	if err != nil || len(second) != 1 {
		t.Fatalf("second: %+v %v", second, err)
	}
	if second[0].ID <= first[0].ID {
		t.Fatalf("ID reused: first %d, second %d", first[0].ID, second[0].ID)
	}
}

func TestUplinkConcurrentLegacyMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	s, err := OpenSQLiteBindingStore(path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.db.Exec(`DROP TABLE admission_uplink_receipts;
CREATE TABLE admission_uplink_receipts (id INTEGER PRIMARY KEY, tenant_id TEXT NOT NULL, identity_id TEXT NOT NULL, exchange_key TEXT NOT NULL, operation TEXT NOT NULL, accepted_at INTEGER NOT NULL, kind TEXT NOT NULL);
CREATE INDEX admission_uplink_exchange ON admission_uplink_receipts(tenant_id,identity_id,exchange_key,accepted_at);
INSERT INTO admission_uplink_receipts VALUES(9,'a','id','','send',1,'effect_completed')`)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	results := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() {
			<-start
			opened, err := OpenSQLiteBindingStore(path)
			if err == nil {
				err = opened.Close()
			}
			results <- err
		}()
	}
	close(start)
	for i := 0; i < 2; i++ {
		if err := <-results; err != nil {
			t.Fatalf("concurrent open: %v", err)
		}
	}
	s, err = OpenSQLiteBindingStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	rows, err := s.ListUplinkReceipts(context.Background(), "a", 0, 10)
	if err != nil || len(rows) != 1 || rows[0].ID != 9 {
		t.Fatalf("legacy row: %+v %v", rows, err)
	}
}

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
