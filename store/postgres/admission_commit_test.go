package postgres_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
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
	if err := s.CommitExisting(ctx, "existing", "tenant", "restored", "f", "digest", effect); err != nil {
		t.Fatal(err)
	}
	if err := s.CommitExisting(ctx, "existing", "tenant", "restored", "f", "digest", effect); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 {
		t.Fatalf("existing replay calls %d", calls.Load())
	}
}

type admissionFixture struct {
	store *postgres.AdmissionStore
	regs  *postgres.Registrations
	raw   *sql.DB
}

func openAdmission(t *testing.T) admissionFixture {
	t.Helper()
	dsn := testDSN(t)
	db, err := postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	raw, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { raw.Close() })
	return admissionFixture{postgres.NewAdmissionStore(db), db.Registrations().(*postgres.Registrations), raw}
}

func (f admissionFixture) wantRows(t *testing.T, want map[string]int) {
	t.Helper()
	for table, n := range want {
		var got int
		if err := f.raw.QueryRow("SELECT count(*) FROM " + table).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != n {
			t.Errorf("%s: %d rows, want %d", table, got, n)
		}
	}
}

func admissionSample() (admission.Binding, admission.Receipt) {
	now := time.Now().UTC()
	return admission.Binding{ExchangeID: "ex", TenantID: "tenant", IdentityID: "identity", Fingerprint: "fp", RequestDigest: "request", DecisionDigest: "decision", Endpoint: "device"},
		admission.Receipt{DecisionID: "id", ReservationID: "reservation", DecisionDigest: "decision", IssuedAt: now, ExpiresAt: now.Add(time.Hour)}
}

// TestAdmissionEffectRollback writes a registration before each failure, so a
// commit method that keeps the transaction leaves rows behind.
func TestAdmissionEffectRollback(t *testing.T) {
	ctx := context.Background()
	b, r := admissionSample()
	boom := errors.New("boom")
	methods := []struct {
		name       string
		identities int // admitted before the commit
		commit     func(*postgres.AdmissionStore, func(*sql.Tx) error) error
	}{
		{"CommitAdmitted", 0, func(s *postgres.AdmissionStore, effect func(*sql.Tx) error) error {
			return s.CommitAdmitted(ctx, b, r, effect)
		}},
		{"CommitExisting", 1, func(s *postgres.AdmissionStore, effect func(*sql.Tx) error) error {
			return s.CommitExisting(ctx, b.ExchangeID, b.TenantID, b.IdentityID, b.Fingerprint, b.RequestDigest, effect)
		}},
		{"CommitRestored", 0, func(s *postgres.AdmissionStore, effect func(*sql.Tx) error) error {
			return s.CommitRestored(ctx, effect)
		}},
	}
	for _, m := range methods {
		for _, panics := range []bool{false, true} {
			name := m.name + "/error"
			if panics {
				name = m.name + "/panic"
			}
			t.Run(name, func(t *testing.T) {
				f := openAdmission(t)
				if m.identities > 0 {
					if err := f.store.GrandfatherIdentities(ctx, b.TenantID, []string{b.IdentityID}); err != nil {
						t.Fatal(err)
					}
				}
				wrote := false
				effect := func(tx *sql.Tx) error {
					if _, err := f.regs.AddTx(ctx, tx, &server.Registration{ID: "reg", Endpoint: "device"}); err != nil {
						return err
					}
					wrote = true
					if panics {
						panic(boom)
					}
					return boom
				}
				err, recovered := func() (err error, recovered any) {
					defer func() { recovered = recover() }()
					return m.commit(f.store, effect), nil
				}()
				if panics && recovered != boom {
					t.Errorf("recovered %v, want %v", recovered, boom)
				}
				if !panics && (recovered != nil || !errors.Is(err, boom)) {
					t.Errorf("err %v, recovered %v, want error %v", err, recovered, boom)
				}
				if !wrote {
					t.Fatal("effect did not write a registration")
				}
				f.wantRows(t, map[string]int{
					"admission_exchange_bindings": 0,
					"admission_receipts":          0,
					"admission_identities":        0,
					"admission_stable_identities": m.identities,
					"registrations":               0,
				})
			})
		}
	}
}

func TestAdmissionReplayConflicts(t *testing.T) {
	ctx := context.Background()
	f := openAdmission(t)
	b, r := admissionSample()
	calls := 0
	effect := func(*sql.Tx) error { calls++; return nil }
	if err := f.store.CommitAdmitted(ctx, b, r, effect); err != nil {
		t.Fatal(err)
	}
	if err := f.store.CommitExisting(ctx, "existing", b.TenantID, b.IdentityID, b.Fingerprint, "digest", effect); err != nil {
		t.Fatal(err)
	}
	decision, reservation := r, r
	decision.DecisionID = "other"
	reservation.ReservationID = "other"
	for name, err := range map[string]error{
		"decision ID":                   f.store.CommitAdmitted(ctx, b, decision, effect),
		"reservation ID":                f.store.CommitAdmitted(ctx, b, reservation, effect),
		"existing with other digest":    f.store.CommitExisting(ctx, "existing", b.TenantID, b.IdentityID, b.Fingerprint, "other", effect),
		"existing on admitted exchange": f.store.CommitExisting(ctx, b.ExchangeID, b.TenantID, b.IdentityID, b.Fingerprint, b.RequestDigest, effect),
	} {
		if !errors.Is(err, admission.ErrBindingConflict) {
			t.Errorf("%s: %v, want ErrBindingConflict", name, err)
		}
	}
	if calls != 2 {
		t.Errorf("effect ran %d times, want 2", calls)
	}
	f.wantRows(t, map[string]int{"admission_exchange_bindings": 2, "admission_receipts": 2})
}

func TestAdmissionCommitRestored(t *testing.T) {
	ctx := context.Background()
	f := openAdmission(t)
	if err := f.store.CommitRestored(ctx, func(tx *sql.Tx) error {
		_, err := f.regs.AddTx(ctx, tx, &server.Registration{ID: "reg", Endpoint: "device"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	f.wantRows(t, map[string]int{"registrations": 1, "admission_exchange_bindings": 0, "admission_receipts": 0})
}

// Opposite input orders deadlocked (SQLSTATE 40P01) when rows were inserted in
// the caller's order.
func TestAdmissionGrandfatherConcurrentOrder(t *testing.T) {
	f := openAdmission(t)
	const n = 3000
	up := make([]string, n)
	for i := range up {
		up[i] = fmt.Sprintf("identity-%04d", i)
	}
	down := slices.Clone(up)
	slices.Reverse(down)
	original := slices.Clone(down)
	var wg sync.WaitGroup
	for _, ids := range [][]string{up, down} {
		wg.Go(func() {
			if err := f.store.GrandfatherIdentities(context.Background(), "tenant", ids); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if !slices.Equal(down, original) {
		t.Error("GrandfatherIdentities reordered the caller's slice")
	}
	f.wantRows(t, map[string]int{"admission_stable_identities": n})
}
