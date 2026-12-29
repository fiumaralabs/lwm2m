package postgres_test

import (
	"testing"

	"github.com/fiumaralabs/lwm2m/apiv1"
	"github.com/fiumaralabs/lwm2m/store/postgres"
)

func estConfigs(t *testing.T, db *postgres.DB) apiv1.ESTConfigStore {
	t.Helper()
	p, ok := any(db).(interface{ ESTConfigs() apiv1.ESTConfigStore })
	if !ok {
		t.Fatal("PostgreSQL EST config store not implemented")
	}
	return p.ESTConfigs()
}

func TestESTConfigContract(t *testing.T) {
	db, err := postgres.OpenDB(testDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := estConfigs(t, db)
	first := apiv1.ESTConfig{Enabled: true, Certificate: "cert", PrivateKey: "key", ValidityDays: 123, Selector: "selector"}
	second := apiv1.ESTConfig{Certificate: "other", PrivateKey: "other key", ValidityDays: 5, Selector: "new"}
	if _, ok := s.Get("missing"); ok {
		t.Fatal("missing tenant exists")
	}
	if s.Put("one", first) {
		t.Fatal("first put reported overwrite")
	}
	if _, ok := s.Get("two"); ok {
		t.Fatal("tenant leak")
	}
	if s.Put("two", first) {
		t.Fatal("other tenant reported overwrite")
	}
	if !s.Put("one", second) {
		t.Fatal("overwrite not reported")
	}
	if got, ok := s.Get("one"); !ok || got != second {
		t.Fatalf("overwritten config: %+v %v", got, ok)
	}
	if got, ok := s.Get("two"); !ok || got != first {
		t.Fatalf("other tenant: %+v %v", got, ok)
	}
}

func TestESTConfigReopen(t *testing.T) {
	dsn := testDSN(t)
	db, err := postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	want := apiv1.ESTConfig{Enabled: true, Certificate: "certificate", PrivateKey: "private key", ValidityDays: 42, Selector: "/3/0"}
	if estConfigs(t, db).Put("tenant", want) {
		t.Fatal("unexpected overwrite")
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if got, ok := estConfigs(t, db).Get("tenant"); !ok || got != want {
		t.Fatalf("after reopen: %+v %v", got, ok)
	}
	if _, ok := estConfigs(t, db).Get("other"); ok {
		t.Fatal("tenant leak after reopen")
	}
}
