package admission

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestReceiptRunHighWaterOldSchemaUpgrade(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "db")
	s, err := OpenSQLiteBindingStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.OpenRun(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.GrandfatherIdentities(ctx, "a", []string{"id"}); err != nil {
		t.Fatal(err)
	}
	accepted := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	if _, err := s.RecordUplink(ctx, "a", "id", "", "send", accepted); err != nil {
		t.Fatal(err)
	}
	// Simulate an abandoned run written before the high-water migration existed.
	if _, err := s.db.Exec(`ALTER TABLE admission_receipt_runs DROP COLUMN high_water_ns`); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	// The migration must persist its backfill even if the process exits before OpenRun.
	s, err = OpenSQLiteBindingStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = OpenSQLiteBindingStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.OpenRun(ctx); err != nil {
		t.Fatal(err)
	}
	for _, tenant := range []string{"a", "other"} {
		gaps, err := s.ReceiptGaps(ctx, tenant, accepted, accepted)
		if err != nil || len(gaps) == 0 {
			t.Fatalf("tenant %q: missing recovered gap at durable receipt: gaps=%v err=%v", tenant, gaps, err)
		}
	}
}
