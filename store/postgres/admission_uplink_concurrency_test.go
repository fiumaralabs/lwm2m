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
	"github.com/fiumaralabs/lwm2m/internal/receipttesthook"
	"github.com/fiumaralabs/lwm2m/store/postgres"
)

// openUplinkPair returns two stores with separate pools, plus a raw connection pool.
func openUplinkPair(t *testing.T) (*postgres.AdmissionStore, *postgres.AdmissionStore, *sql.DB) {
	t.Helper()
	dsn := testDSN(t)
	var stores [2]*postgres.AdmissionStore
	for i := range stores {
		db, err := postgres.OpenDB(dsn)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		stores[i] = postgres.NewAdmissionStore(db)
	}
	raw, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { raw.Close() })
	admit(t, stores[0], "a", "b")
	return stores[0], stores[1], raw
}

func mustExec(t *testing.T, db interface {
	Exec(string, ...any) (sql.Result, error)
}, query string, args ...any) {
	t.Helper()
	if _, err := db.Exec(query, args...); err != nil {
		t.Fatal(err)
	}
}

// waitBlockedBy waits until a session is queued behind a lock held by tx.
func waitBlockedBy(t *testing.T, tx *sql.Tx) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		var blocked bool
		if err := tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM pg_locks WHERE NOT granted AND pg_backend_pid() = ANY(pg_blocking_pids(pid)))`).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		if blocked {
			return
		}
	}
	t.Fatal("no session blocked on the held lock")
}

func TestAdmissionUplinkConcurrentDuplicate(t *testing.T) {
	first, second, _ := openUplinkPair(t)
	var fresh atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		s := first
		if i%2 == 1 {
			s = second
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			ok, err := s.RecordCompletedUplink(context.Background(), "a", "id", "same", "send", time.Unix(1700000000, 0))
			if err != nil {
				t.Error(err)
			}
			if ok {
				fresh.Add(1)
			}
		}()
	}
	wg.Wait()
	if fresh.Load() != 1 || len(list(t, first, "a", 0, 20)) != 1 {
		t.Fatalf("fresh=%d", fresh.Load())
	}
}

// Identity values are allocated before commit, so an unserialized writer could
// commit a lower ID after a reader's cursor has already passed it.
func TestAdmissionUplinkIDsCommitInOrder(t *testing.T) {
	first, second, raw := openUplinkPair(t)
	mustExec(t, raw, `CREATE FUNCTION slow_a() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN PERFORM pg_sleep(0.3); RETURN NEW; END $$`)
	mustExec(t, raw, `CREATE TRIGGER slow_a AFTER INSERT ON admission_uplink_receipts FOR EACH ROW WHEN (NEW.exchange_key='slow') EXECUTE FUNCTION slow_a()`)
	slow := make(chan error, 1)
	go func() {
		_, err := first.RecordCompletedUplink(context.Background(), "a", "id", "slow", "send", time.Now())
		slow <- err
	}()
	time.Sleep(100 * time.Millisecond)
	if _, err := second.RecordCompletedUplink(context.Background(), "a", "id", "fast", "send", time.Now()); err != nil {
		t.Fatal(err)
	}
	page := list(t, second, "a", 0, 10)
	if err := <-slow; err != nil {
		t.Fatal(err)
	}
	page = append(page, list(t, second, "a", page[len(page)-1].ID, 10)...)
	if len(page) != 2 {
		t.Fatalf("cursor skipped a receipt: %+v", page)
	}
}

func TestAdmissionUplinkDeadlinePublishesGap(t *testing.T) {
	s, _, raw := openUplinkPair(t)
	at := time.Unix(1700000000, 0).UTC()
	tx, err := raw.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	mustExec(t, tx, `LOCK TABLE admission_uplink_stream IN ACCESS EXCLUSIVE MODE`)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, err := s.RecordCompletedUplink(ctx, "a", "id", "", "send", at); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("locked write: %v", err)
	}
	if gaps := gapsAt(t, s, "a", at); len(gaps) != 1 || gaps[0].Reason != "receipt_write_failed" {
		t.Fatalf("missing deadline gap: %+v", gaps)
	}
}

func TestAdmissionUplinkFailureCarriesGapAtomically(t *testing.T) {
	s, _, raw := openUplinkPair(t)
	ctx, at := context.Background(), time.Unix(1700000000, 0).UTC()
	mustExec(t, raw, `CREATE FUNCTION fail() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'injected'; END $$`)
	for i, step := range []struct{ tenant, table string }{{"a", "admission_uplink_receipts"}, {"b", "admission_receipt_gaps"}} {
		mustExec(t, raw, `CREATE TRIGGER fail BEFORE INSERT ON `+step.table+` FOR EACH ROW EXECUTE FUNCTION fail()`)
		if _, err := s.RecordCompletedUplink(ctx, step.tenant, "id", "", "send", at.Add(time.Duration(i)*time.Second)); err == nil {
			t.Fatalf("expected %s failure", step.table)
		}
		mustExec(t, raw, `DROP TRIGGER fail ON `+step.table)
	}
	if rows := list(t, s, "b", 0, 10); len(rows) != 0 {
		t.Fatalf("receipt committed without its gaps: %+v", rows)
	}
	if fresh, err := s.RecordCompletedUplink(ctx, "b", "id", "", "send", at.Add(2*time.Second)); err != nil || !fresh || s.HasPendingReceiptGaps() {
		t.Fatalf("retry: %v %v", fresh, err)
	}
	if len(gapsAt(t, s, "a", at)) != 1 || len(gapsAt(t, s, "b", at.Add(time.Second))) != 1 {
		t.Fatal("failed writes left no durable gap")
	}
}

func TestAdmissionUplinkFlushesGapPublishedDuringCommit(t *testing.T) {
	s, other, _ := openUplinkPair(t)
	at := time.Unix(1700000000, 0).UTC()
	var once sync.Once
	receipttesthook.AfterReceiptCommit = func() {
		once.Do(func() {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			if _, err := s.RecordCompletedUplink(ctx, "b", "id", "", "send", at); !errors.Is(err, context.Canceled) {
				t.Errorf("canceled write: %v", err)
			}
		})
	}
	defer func() { receipttesthook.AfterReceiptCommit = nil }()
	if _, err := s.RecordCompletedUplink(context.Background(), "a", "id", "", "send", at); err != nil {
		t.Fatal(err)
	}
	if s.HasPendingReceiptGaps() || len(gapsAt(t, other, "b", at)) != 1 {
		t.Fatal("late gap was not durable before acknowledgement")
	}
}

func TestAdmissionUplinkPruneRollback(t *testing.T) {
	s, _, raw := openUplinkPair(t)
	ctx := context.Background()
	if _, err := s.RecordCompletedUplink(ctx, "a", "id", "", "send", time.Now()); err != nil {
		t.Fatal(err)
	}
	mustExec(t, raw, `CREATE FUNCTION fail() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'injected'; END $$`)
	mustExec(t, raw, `CREATE TRIGGER fail AFTER INSERT ON admission_uplink_floors FOR EACH ROW EXECUTE FUNCTION fail()`)
	if _, _, err := s.PruneUplinkReceipts(ctx, "a", 1000); err == nil {
		t.Fatal("expected floor failure")
	}
	if floor, err := s.UplinkRetentionFloor(ctx, "a"); err != nil || floor != 0 || len(list(t, s, "a", 0, 10)) != 1 {
		t.Fatalf("prune was not atomic: floor=%d err=%v", floor, err)
	}
}

// SQLite attributes receipts to the open run with triggers.
func TestAdmissionReceiptRunTracksTenants(t *testing.T) {
	s, next, raw := openUplinkPair(t)
	ctx, at := context.Background(), time.Now().UTC()
	record := func(tenant, exchange string) {
		t.Helper()
		if _, err := s.RecordUplink(ctx, tenant, "id", exchange, "send", at); err != nil {
			t.Fatal(err)
		}
	}
	record("b", "before-run")
	openRun(t, s)
	record("a", "x")
	record("a", "y")
	var tenants string
	if err := raw.QueryRow(`SELECT COALESCE(string_agg(t.tenant_id,',' ORDER BY t.tenant_id),'') FROM admission_receipt_run_tenants t JOIN admission_receipt_runs r ON r.id=t.run_id WHERE r.closed=0`).Scan(&tenants); err != nil || tenants != "a" {
		t.Fatalf("open run tenants after insert: %q %v", tenants, err)
	}
	// Completing an older acceptance attributes its tenant too.
	if fresh, err := s.RecordCompletedUplink(ctx, "b", "id", "before-run", "send", at); err != nil || !fresh {
		t.Fatalf("upgrade: %v %v", fresh, err)
	}
	openRun(t, next)
	if err := raw.QueryRow(`SELECT COALESCE(string_agg(tenant_id,',' ORDER BY tenant_id),'') FROM admission_receipt_gaps WHERE reason='unclean_shutdown'`).Scan(&tenants); err != nil || tenants != ",a,b" {
		t.Fatalf("recovered tenants: %q %v", tenants, err)
	}
}

func TestAdmissionReceiptRunRecoveryWaitsForAdvance(t *testing.T) {
	s, next, raw := openUplinkPair(t)
	openRun(t, s)
	future := time.Now().Add(time.Hour).UTC()
	tx, err := raw.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	mustExec(t, tx, `UPDATE admission_receipt_runs SET high_water_ns=$1 WHERE closed=0`, future.UnixNano())
	opened := make(chan error, 1)
	go func() { _, err := tryOpenRun(next); opened <- err }()
	waitBlockedBy(t, tx)
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-opened; err != nil {
		t.Fatal(err)
	}
	if gaps := gapsAt(t, next, "a", future); len(gaps) != 1 || gaps[0].Reason != "unclean_shutdown" {
		t.Fatalf("recovery missed a concurrent advance: %+v", gaps)
	}
	if err := s.AdvanceReceiptRun(context.Background(), future.Add(admission.ReceiptDedupWindow)); err != nil {
		t.Fatalf("advance after takeover: %v", err)
	}
}
