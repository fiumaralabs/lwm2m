package admission

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

func TestReceiptIDLegacyMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`CREATE TABLE admission_uplink_receipts (id INTEGER PRIMARY KEY AUTOINCREMENT, tenant_id TEXT NOT NULL, identity_id TEXT NOT NULL, exchange_key TEXT NOT NULL, operation TEXT NOT NULL, accepted_at INTEGER NOT NULL, kind TEXT NOT NULL, first_accepted_at INTEGER); INSERT INTO admission_uplink_receipts (tenant_id,identity_id,exchange_key,operation,accepted_at,kind) VALUES ('a','i','one','send',100,'existing_admission'),('a','i','two','send',100,'existing_admission')`)
	if err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := OpenSQLiteBindingStore(path)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := s.ListUplinkReceipts(context.Background(), "a", 0, 10)
	if err != nil || len(rows) != 2 {
		t.Fatalf("rows=%v err=%v", rows, err)
	}
	if rows[0].ReceiptID == "" || rows[1].ReceiptID == "" || rows[0].ReceiptID == rows[1].ReceiptID {
		t.Fatalf("ids: %+v", rows)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = OpenSQLiteBindingStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	again, err := s.ListUplinkReceipts(context.Background(), "a", 0, 10)
	if err != nil || len(again) != 2 || again[0].ReceiptID != rows[0].ReceiptID || again[1].ReceiptID != rows[1].ReceiptID {
		t.Fatalf("reopen: %v %v", again, err)
	}
}
