package postgres_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/admission"
	"github.com/fiumaralabs/lwm2m/store/postgres"
)

var pendingNow = time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)

func noEffect(*sql.Tx) error { return nil }

func bodyDigest(body string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(body))) }

func pendingDecision(id, body string) (admission.Binding, admission.Receipt) {
	return admission.Binding{ExchangeID: id, TenantID: "tenant", IdentityID: "device", Fingerprint: "fp", RequestDigest: bodyDigest(body), DecisionDigest: "decision"},
		admission.Receipt{Kind: "admitted", DecisionID: "id", ReservationID: "reservation", DecisionDigest: "decision", IssuedAt: pendingNow, ExpiresAt: pendingNow.Add(time.Hour)}
}

// openPending returns a store, a separate pool on the same schema, and a bounded context.
func openPending(t *testing.T) (*postgres.AdmissionStore, *sql.DB, context.Context) {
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
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	return postgres.NewAdmissionStore(db), raw, admission.WithReceiptClock(ctx, func() time.Time { return pendingNow })
}

func countRows(t *testing.T, raw *sql.DB, query string, args ...any) (n int) {
	t.Helper()
	if err := raw.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestAdmissionSavePending(t *testing.T) {
	s, raw, ctx := openPending(t)
	body := `{"operation":"Register", "observed_at":"one"}`
	got, err := s.SavePending(ctx, "ex", []byte(body), bodyDigest(body))
	if err != nil || string(got) != body {
		t.Fatalf("first save: %q %v", got, err)
	}
	// Only the observation time may change; the original bytes are returned.
	retry := `{"operation":"Register", "observed_at":"two"}`
	got, err = s.SavePending(ctx, "ex", []byte(retry), bodyDigest(retry))
	if err != nil || !bytes.Equal(got, []byte(body)) {
		t.Fatalf("retry: %q %v", got, err)
	}
	changed := `{"operation":"Bootstrap", "observed_at":"one"}`
	if _, err = s.SavePending(ctx, "ex", []byte(changed), bodyDigest(changed)); !errors.Is(err, admission.ErrBindingConflict) {
		t.Fatalf("changed request: %v", err)
	}
	if _, err = s.SavePending(ctx, "bad", []byte(body), "wrong"); !errors.Is(err, admission.ErrBindingConflict) {
		t.Fatalf("digest mismatch: %v", err)
	}
	if n := countRows(t, raw, `SELECT count(*) FROM admission_pending_exchanges WHERE exchange_id='bad'`); n != 0 {
		t.Fatal("mismatched digest was stored")
	}
	if _, err = raw.Exec(`UPDATE admission_pending_exchanges SET request_digest='corrupt' WHERE exchange_id='ex'`); err != nil {
		t.Fatal(err)
	}
	if _, err = s.SavePending(ctx, "ex", []byte(body), bodyDigest(body)); !errors.Is(err, admission.ErrBindingConflict) {
		t.Fatalf("corrupt stored digest: %v", err)
	}
	b, r := pendingDecision("done", body)
	if err = s.CommitAdmitted(ctx, b, r, noEffect); err != nil {
		t.Fatal(err)
	}
	if _, err = s.SavePending(ctx, "done", []byte(body), bodyDigest(body)); !errors.Is(err, admission.ErrBindingConflict) {
		t.Fatalf("committed exchange: %v", err)
	}
}

func TestAdmissionLookupExchange(t *testing.T) {
	s, raw, ctx := openPending(t)
	expect := func(id string, want admission.ExchangeStatus) admission.Receipt {
		t.Helper()
		status, r, err := s.LookupExchange(ctx, id)
		if err != nil || status != want {
			t.Fatalf("lookup %s: %q %v", id, status, err)
		}
		return r
	}
	unknown := func(ctx context.Context, id string) {
		t.Helper()
		if _, _, err := s.LookupExchange(ctx, id); !errors.Is(err, admission.ErrExchangeUnknown) {
			t.Fatalf("lookup %s: %v", id, err)
		}
	}
	unknown(ctx, "ex")
	if _, err := s.SavePending(ctx, "ex", []byte(`{}`), bodyDigest(`{}`)); err != nil {
		t.Fatal(err)
	}
	expect("ex", admission.ExchangePending)
	b, r := pendingDecision("ex", `{}`)
	if err := s.CommitAdmitted(ctx, b, r, noEffect); err != nil {
		t.Fatal(err)
	}
	if got := expect("ex", admission.ExchangeAccepted); got != r {
		t.Fatalf("receipt: %+v", got)
	}
	unknown(admission.WithReceiptClock(ctx, func() time.Time { return r.ExpiresAt }), "ex")

	if err := s.CommitExisting(ctx, "existing", "tenant", "device", "fp", "digest", noEffect); err != nil {
		t.Fatal(err)
	}
	if got := expect("existing", admission.ExchangeAccepted); got != (admission.Receipt{Kind: "existing_admission"}) {
		t.Fatalf("existing receipt: %+v", got)
	}
	// A bare binding is a replay barrier with no authoritative receipt, even
	// when a pending row is still present.
	if _, err := s.SavePending(ctx, "bare", []byte(`{}`), bodyDigest(`{}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.BindAndMarkApplied(ctx, admission.Binding{ExchangeID: "bare"}); err != nil {
		t.Fatal(err)
	}
	unknown(ctx, "bare")
	for i, row := range []struct{ kind, issued, expires string }{
		{"decision", "", ""}, {"existing_admission", "", "2026-01-01T00:00:00Z"}, {"existing_admission", "invalid", "invalid"},
	} {
		id := fmt.Sprintf("malformed-%d", i)
		if _, err := raw.Exec(`INSERT INTO admission_receipts (exchange_id,decision_id,decision_digest,issued_at,expires_at,committed_at,kind) VALUES ($1,'','',$2,$3,0,$4)`, id, row.issued, row.expires, row.kind); err != nil {
			t.Fatal(err)
		}
		if _, _, err := s.LookupExchange(ctx, id); err == nil || errors.Is(err, admission.ErrExchangeUnknown) {
			t.Fatalf("malformed timestamps %+v: %v", row, err)
		}
	}
}

func TestAdmissionLookupDuringCommitNeverUnknown(t *testing.T) {
	s, _, ctx := openPending(t)
	for i := 0; i < 50; i++ {
		id := fmt.Sprintf("ex-%d", i)
		if _, err := s.SavePending(ctx, id, []byte(`{}`), bodyDigest(`{}`)); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		b, r := pendingDecision(id, `{}`)
		go func() { done <- s.CommitAdmitted(ctx, b, r, noEffect) }()
		for status := admission.ExchangePending; status != admission.ExchangeAccepted; {
			var err error
			if status, _, err = s.LookupExchange(ctx, id); err != nil {
				<-done
				t.Fatalf("lookup %d: %v", i, err)
			}
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
}

func TestAdmissionBindAndMarkApplied(t *testing.T) {
	s, _, ctx := openPending(t)
	b, _ := pendingDecision("ex", `{}`)
	b.Endpoint = "endpoint" // Not stored, so it must not turn a repeat into a conflict.
	const callers = 12
	results := make(chan bool, callers)
	for i := 0; i < callers; i++ {
		go func() {
			already, err := s.BindAndMarkApplied(ctx, b)
			if err != nil {
				t.Error(err)
			}
			results <- already
		}()
	}
	first := 0
	for i := 0; i < callers; i++ {
		if !<-results {
			first++
		}
	}
	if first != 1 {
		t.Fatalf("first applications: %d", first)
	}
	b.IdentityID = "changed"
	if _, err := s.BindAndMarkApplied(ctx, b); !errors.Is(err, admission.ErrBindingConflict) {
		t.Fatalf("changed binding: %v", err)
	}
}

func TestAdmissionPrune(t *testing.T) {
	s, raw, ctx := openPending(t)
	old, oldReceipt := pendingDecision("old", `{}`)
	fresh, freshReceipt := pendingDecision("fresh", `{}`)
	freshReceipt.ExpiresAt = oldReceipt.ExpiresAt.Add(time.Nanosecond)
	if err := s.CommitAdmitted(ctx, old, oldReceipt, noEffect); err != nil {
		t.Fatal(err)
	}
	if err := s.CommitAdmitted(ctx, fresh, freshReceipt, noEffect); err != nil {
		t.Fatal(err)
	}
	legacy := admission.Binding{ExchangeID: "legacy", TenantID: "tenant", IdentityID: "device"}
	if _, err := s.BindAndMarkApplied(ctx, legacy); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SavePending(ctx, "pending", []byte(`{}`), bodyDigest(`{}`)); err != nil {
		t.Fatal(err)
	}
	const receipts = `SELECT count(*) FROM admission_receipts`
	boundary := oldReceipt.ExpiresAt.Add(admission.DefaultBindingRetention)
	if err := s.Prune(ctx, boundary); err != nil {
		t.Fatal(err)
	}
	if n := countRows(t, raw, receipts); n != 2 {
		t.Fatalf("receipts at boundary: %d", n)
	}
	if err := s.Prune(ctx, boundary.Add(time.Nanosecond)); err != nil {
		t.Fatal(err)
	}
	if n := countRows(t, raw, receipts+` WHERE exchange_id='fresh'`); n != 1 || countRows(t, raw, receipts) != 1 {
		t.Fatal("prune did not remove exactly the expired receipt")
	}
	if n := countRows(t, raw, `SELECT count(*) FROM admission_exchange_bindings WHERE exchange_id='old' AND tenant_id='' AND identity_id='' AND fingerprint='' AND request_digest='' AND expires_at IS NULL`); n != 1 {
		t.Fatal("expired binding is not a minimal tombstone")
	}
	if err := s.CommitAdmitted(ctx, old, oldReceipt, func(*sql.Tx) error { t.Error("effect repeated after prune"); return nil }); !errors.Is(err, admission.ErrBindingConflict) {
		t.Fatalf("post-prune replay: %v", err)
	}
	if err := s.CommitAdmitted(ctx, fresh, freshReceipt, noEffect); err != nil {
		t.Fatalf("unexpired replay: %v", err)
	}
	if already, err := s.BindAndMarkApplied(ctx, legacy); err != nil || !already {
		t.Fatalf("binding without expiry: %v %v", already, err)
	}
	if status, _, err := s.LookupExchange(ctx, "pending"); err != nil || status != admission.ExchangePending {
		t.Fatalf("pending after prune: %q %v", status, err)
	}
	if ok, err := s.IsAdmitted(ctx, "tenant", "device", ""); err != nil || !ok {
		t.Fatalf("identity after prune: %v %v", ok, err)
	}
}

// waitBlocked returns when n lock requests matching filter wait, or done has a result.
func waitBlocked(ctx context.Context, raw *sql.DB, done chan error, n int, filter string) error {
	for {
		var waiting int
		if err := raw.QueryRowContext(ctx, `SELECT count(*) FROM pg_locks WHERE NOT granted AND `+filter).Scan(&waiting); err != nil {
			return err
		}
		if waiting >= n || len(done) > 0 {
			return nil
		}
		time.Sleep(time.Millisecond)
	}
}

// A commit is held open after its pending check while a conflicting request is
// saved. The save must wait and then lose, not record a second request.
func TestAdmissionSavePendingWaitsForCommit(t *testing.T) {
	s, raw, ctx := openPending(t)
	b, r := pendingDecision("ex", `{}`)
	saved := make(chan error, 1)
	err := s.CommitAdmitted(ctx, b, r, func(*sql.Tx) error {
		go func() {
			_, err := s.SavePending(ctx, "ex", []byte(`{"other":1}`), bodyDigest(`{"other":1}`))
			saved <- err
		}()
		return waitBlocked(ctx, raw, saved, 1, `locktype='advisory'`)
	})
	if err != nil {
		t.Fatal(err)
	}
	if err = <-saved; !errors.Is(err, admission.ErrBindingConflict) {
		t.Errorf("commit and conflicting save both succeeded: %v", err)
	}
	if n := countRows(t, raw, `SELECT count(*) FROM admission_pending_exchanges`); n != 0 {
		t.Errorf("orphaned pending rows: %d", n)
	}
}

// A save is held open before its insert while a conflicting decision commits.
// The commit must wait, see the saved request and fail without its effect.
func TestAdmissionCommitWaitsForSavePending(t *testing.T) {
	s, raw, ctx := openPending(t)
	hold, err := raw.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Rollback()
	if _, err = hold.Exec(`LOCK TABLE admission_pending_exchanges IN SHARE MODE`); err != nil {
		t.Fatal(err)
	}
	const onTable = `relation='admission_pending_exchanges'::regclass`
	saved, committed := make(chan error, 1), make(chan error, 1)
	go func() {
		_, err := s.SavePending(ctx, "ex", []byte(`{"other":1}`), bodyDigest(`{"other":1}`))
		saved <- err
	}()
	if err = waitBlocked(ctx, raw, saved, 1, onTable); err != nil {
		t.Fatal(err)
	}
	effects := 0
	b, r := pendingDecision("ex", `{}`)
	go func() {
		committed <- s.CommitAdmitted(ctx, b, r, func(*sql.Tx) error { effects++; return nil })
	}()
	if err = waitBlocked(ctx, raw, committed, 2, `(locktype='advisory' OR `+onTable+`)`); err != nil {
		t.Fatal(err)
	}
	if err = hold.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err = <-saved; err != nil {
		t.Fatal(err)
	}
	if err = <-committed; !errors.Is(err, admission.ErrBindingConflict) || effects != 0 {
		t.Errorf("commit after conflicting save: err=%v effects=%d", err, effects)
	}
	if status, _, err := s.LookupExchange(ctx, "ex"); err != nil || status != admission.ExchangePending {
		t.Errorf("lookup: %q %v", status, err)
	}
}
