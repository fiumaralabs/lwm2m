package admission

import (
	"context"
	"path/filepath"
	"testing"
)

func TestGrandfatherIdentitiesAtomicAndIdempotent(t *testing.T) {
	s, err := OpenSQLiteBindingStore(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	if _, err := s.db.Exec(`CREATE TRIGGER fail_grandfather BEFORE INSERT ON admission_stable_identities WHEN NEW.identity_id='bad' BEGIN SELECT RAISE(ABORT, 'injected failure'); END`); err != nil {
		t.Fatal(err)
	}
	if err := s.GrandfatherIdentities(ctx, "default", []string{"good", "bad"}); err == nil {
		t.Fatal("expected transaction failure")
	}
	if ok, err := s.IsAdmitted(ctx, "default", "good", ""); err != nil || ok {
		t.Fatalf("partial transaction: %v %v", ok, err)
	}
	if _, err := s.db.Exec(`DROP TRIGGER fail_grandfather`); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := s.GrandfatherIdentities(ctx, "default", []string{"good", "bad"}); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"good", "bad"} {
		if ok, err := s.IsAdmitted(ctx, "default", id, ""); err != nil || !ok {
			t.Fatalf("%s: %v %v", id, ok, err)
		}
	}
}
