package admission

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"
)

func TestLegacyIdentityEndpointMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`CREATE TABLE admission_stable_identities (tenant_id TEXT NOT NULL, identity_id TEXT NOT NULL, PRIMARY KEY (tenant_id, identity_id)); INSERT INTO admission_stable_identities VALUES ('a','legacy'); CREATE TABLE admission_uplink_receipts (id INTEGER PRIMARY KEY, tenant_id TEXT NOT NULL, identity_id TEXT NOT NULL, exchange_key TEXT NOT NULL, operation TEXT NOT NULL, accepted_at INTEGER NOT NULL, kind TEXT NOT NULL); INSERT INTO admission_uplink_receipts VALUES (1,'a','legacy','','send',1,'effect_completed')`)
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
	defer s.Close()
	rows, err := s.ListUplinkReceipts(context.Background(), "a", 0, 10)
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows=%v err=%v", rows, err)
	}
	b, err := json.Marshal(rows[0])
	if err != nil {
		t.Fatal(err)
	}
	var item map[string]any
	if err = json.Unmarshal(b, &item); err != nil {
		t.Fatal(err)
	}
	if v, ok := item["endpoint"]; !ok || v != nil {
		t.Fatalf("legacy endpoint = %s", b)
	}
	if item["payload_bytes"] != float64(0) {
		t.Fatalf("legacy payload bytes = %s", b)
	}
}

func TestMemoryAdmissionRetainsEndpoint(t *testing.T) {
	s := NewMemoryBindingStore()
	ctx := context.Background()
	b := Binding{ExchangeID: "x", TenantID: "a", IdentityID: "id", DecisionDigest: "d", Endpoint: "device"}
	r := Receipt{DecisionDigest: "d", ExpiresAt: time.Now().Add(time.Hour)}
	if err := s.CommitAdmitted(ctx, b, r, func(*sql.Tx) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if got := s.admitted[stableIdentity{"a", "id"}]; got != "device" {
		t.Fatalf("endpoint = %q", got)
	}
	if _, ok := s.admitted[stableIdentity{"other", "id"}]; ok {
		t.Fatal("identity leaked to another tenant")
	}
}

func TestReceiptEndpointsAreTenantScopedAndDurable(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "db")
	s, err := OpenSQLiteBindingStore(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, tenant := range []string{"a", "b"} {
		b := Binding{ExchangeID: tenant, TenantID: tenant, IdentityID: "shared", DecisionDigest: "d", Endpoint: "device-" + tenant}
		r := Receipt{DecisionDigest: "d", ExpiresAt: time.Now().Add(time.Hour)}
		if err := s.CommitAdmitted(ctx, b, r, func(*sql.Tx) error { return nil }); err != nil {
			t.Fatal(err)
		}
		if _, err := s.RecordCompletedUplink(ctx, tenant, "shared", "", "send", time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = OpenSQLiteBindingStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, tenant := range []string{"a", "b"} {
		rows, err := s.ListUplinkReceipts(ctx, tenant, 0, 10)
		if err != nil || len(rows) != 1 || rows[0].Endpoint == nil || *rows[0].Endpoint != "device-"+tenant {
			t.Fatalf("tenant %s: %+v %v", tenant, rows, err)
		}
	}
}
