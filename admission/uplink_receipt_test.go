package admission

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestUplinkReceiptRestartAndMIDReuse(t *testing.T) {
	path := filepath.Join(t.TempDir(), "receipts.db")
	now := time.Unix(1700000000, 0)
	s, err := OpenSQLiteBindingStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.GrandfatherIdentities(context.Background(), "a", []string{"id"}); err != nil {
		t.Fatal(err)
	}
	record := func(tenant string, at time.Time) bool {
		t.Helper()
		fresh, err := s.RecordUplink(context.Background(), tenant, "id", "peer:42", "send", at)
		if err != nil {
			t.Fatal(err)
		}
		return fresh
	}
	if !record("a", now) {
		t.Fatal("first receipt missing")
	}
	s.Close()
	s, err = OpenSQLiteBindingStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if record("a", now.Add(time.Second)) {
		t.Fatal("duplicate across restart")
	}
	if !record("a", now.Add(247*time.Second)) {
		t.Fatal("MID reuse suppressed")
	}
	if _, err := s.RecordUplink(context.Background(), "b", "id", "peer:42", "send", now); err == nil {
		t.Fatal("unadmitted tenant accepted")
	}
	var count int
	if err := s.db.QueryRow(`SELECT count(*) FROM admission_uplink_receipts WHERE tenant_id='a'`).Scan(&count); err != nil || count != 2 {
		t.Fatalf("receipts=%d err=%v", count, err)
	}
	if err := s.GrandfatherIdentities(context.Background(), "b", []string{"id"}); err != nil {
		t.Fatal(err)
	}
	if !record("b", now) {
		t.Fatal("tenant collision")
	}
	for _, key := range []string{"other-peer:42", "", ""} {
		fresh, err := s.RecordUplink(context.Background(), "a", "id", key, "notify", now)
		if err != nil || !fresh {
			t.Fatalf("independent exchange %q: %v %v", key, fresh, err)
		}
	}
	s.Close()
	if _, err := s.RecordUplink(context.Background(), "a", "id", "new", "send", now); err == nil {
		t.Fatal("closed database accepted receipt")
	}
}
