package postgres_test

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/admission"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store/postgres"
)

func TestAdmissionCommitContract(t *testing.T) {
	dsn := testDSN(t)
	db, err := postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := postgres.NewAdmissionStore(db)
	regs := db.Registrations().(*postgres.Registrations)
	ctx := context.Background()
	b := admission.Binding{ExchangeID: "ex", TenantID: "tenant", IdentityID: "identity", Fingerprint: "fp", RequestDigest: "request", DecisionDigest: "decision", Endpoint: "device"}
	now := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	ctx = admission.WithReceiptClock(ctx, func() time.Time { return now })
	r := admission.Receipt{DecisionID: "id", DecisionDigest: "decision", IssuedAt: now, ExpiresAt: now.Add(time.Hour)}
	boom := errors.New("rollback")
	effect := func(tx *sql.Tx) error {
		_, err := regs.AddTx(ctx, tx, &server.Registration{ID: "reg", Endpoint: "device"})
		if err != nil {
			return err
		}
		return boom
	}
	if err := s.CommitAdmitted(ctx, b, r, effect); !errors.Is(err, boom) {
		t.Fatalf("rollback: %v", err)
	}
	if _, ok := regs.ByEndpoint("device"); ok {
		t.Fatal("registration survived rollback")
	}
	raw, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	for _, table := range []string{"admission_exchange_bindings", "admission_receipts", "admission_identities", "admission_stable_identities"} {
		var count int
		if err := raw.QueryRow("SELECT count(*) FROM " + table).Scan(&count); err != nil || count != 0 {
			t.Fatalf("%s: %d %v", table, count, err)
		}
	}
	expired := r
	expired.ExpiresAt = now
	var expiry *admission.ReceiptExpiredError
	if err := s.CommitAdmitted(ctx, b, expired, effect); !errors.As(err, &expiry) {
		t.Fatalf("expiry: %v", err)
	}
	if ok, err := s.IsAdmitted(ctx, "tenant", "identity", ""); err != nil || ok {
		t.Fatalf("identity survived rollback: %v %v", ok, err)
	}
	var calls atomic.Int32
	effect = func(tx *sql.Tx) error {
		calls.Add(1)
		_, err := regs.AddTx(ctx, tx, &server.Registration{ID: "reg", Endpoint: "device"})
		return err
	}
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := s.CommitAdmitted(ctx, b, r, effect); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if calls.Load() != 1 {
		t.Fatalf("effect calls %d", calls.Load())
	}
	if _, ok := regs.ByEndpoint("device"); !ok {
		t.Fatal("registration missing")
	}
	conflict := b
	conflict.RequestDigest = "different"
	if !errors.Is(s.CommitAdmitted(ctx, conflict, r, effect), admission.ErrBindingConflict) {
		t.Fatal("expected conflict")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	regs = reopened.Registrations().(*postgres.Registrations)
	s = postgres.NewAdmissionStore(reopened)
	if ok, err := s.IsAdmitted(ctx, "tenant", "identity", "different"); err != nil || !ok {
		t.Fatalf("reopen identity: %v %v", ok, err)
	}
	if err := s.GrandfatherIdentities(ctx, "tenant", []string{"restored", "restored"}); err != nil {
		t.Fatal(err)
	}
	ids, err := s.AdmittedIdentities(ctx, "tenant")
	if err != nil || len(ids) != 2 {
		t.Fatalf("ids=%v err=%v", ids, err)
	}
	if err := s.CommitExisting(ctx, "missing", "other", "restored", "f", "digest", effect); !errors.Is(err, admission.ErrNotAdmitted) {
		t.Fatalf("tenant isolation: %v", err)
	}
	if err := s.CommitExisting(ctx, "rollback-existing", "tenant", "restored", "f", "digest", func(*sql.Tx) error { return boom }); !errors.Is(err, boom) {
		t.Fatalf("existing rollback: %v", err)
	}
	if err := s.CommitExisting(ctx, "existing", "tenant", "restored", "f", "digest", effect); err != nil {
		t.Fatal(err)
	}
	if err := s.CommitExisting(ctx, "existing", "tenant", "restored", "f", "digest", effect); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 {
		t.Fatalf("existing replay calls %d", calls.Load())
	}
	if err := s.CommitRestored(ctx, func(tx *sql.Tx) error { return boom }); !errors.Is(err, boom) {
		t.Fatalf("restored: %v", err)
	}
}
