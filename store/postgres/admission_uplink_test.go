package postgres_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/admission"
	"github.com/fiumaralabs/lwm2m/apiv1"
	"github.com/fiumaralabs/lwm2m/store/postgres"
)

type uplinkStore interface {
	apiv1.UplinkReceiptStore
	GrandfatherIdentities(context.Context, string, []string) error
	HasUplink(context.Context, string, string, string, time.Time) (bool, error)
	RecordUplink(context.Context, string, string, string, string, time.Time) (bool, error)
	RecordCompletedUplink(context.Context, string, string, string, string, time.Time) (bool, error)
	RecordCompletedUplinkAtFirstAcceptance(context.Context, string, string, string, string, time.Time, time.Time) (bool, error)
	RecordCompletedUplinkBytes(context.Context, string, string, string, string, time.Time, time.Time, int) (bool, error)
	LatestUplinkReceiptTime(context.Context) (time.Time, error)
	SetUplinkRetentionFloor(context.Context, string, int64) error
	PruneUplinkReceipts(context.Context, string, int64) (int64, int64, error)
	UplinkUpgradeCursorKnown(context.Context, string, int64) (bool, error)
	RecordReceiptGap(context.Context, string, time.Time, time.Time, string) error
	ReceiptGaps(context.Context, string, time.Time, time.Time) ([]admission.ReceiptGap, error)
	HasPendingReceiptGaps() bool
	MarkPendingReceiptGap(context.Context, string, time.Time, time.Time, string) error
	AdvanceReceiptRun(context.Context, time.Time) error
	BeginReceiptEffect() (func(), error)
	Close() error
}

type receiptRun interface {
	CloseRun(context.Context) error
	CloseRunIfNoPending(context.Context) error
}

func openRun(t *testing.T, s uplinkStore) receiptRun {
	t.Helper()
	run, err := tryOpenRun(s)
	if err != nil {
		t.Fatal(err)
	}
	return run
}

func tryOpenRun(s uplinkStore) (receiptRun, error) {
	if s, ok := s.(*postgres.AdmissionStore); ok {
		return s.OpenRun(context.Background())
	}
	return s.(*admission.SQLiteBindingStore).OpenRun(context.Background())
}

// eachUplinkStore runs one contract against the SQLite reference and PostgreSQL.
// Every open call simulates a process restart on the same database.
func eachUplinkStore(t *testing.T, contract func(t *testing.T, open func() uplinkStore)) {
	t.Run("sqlite", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "admission.db")
		var s *admission.SQLiteBindingStore
		t.Cleanup(func() { s.Close() })
		contract(t, func() uplinkStore {
			if s != nil {
				s.Close()
			}
			var err error
			if s, err = admission.OpenSQLiteBindingStore(path); err != nil {
				t.Fatal(err)
			}
			return s
		})
	})
	t.Run("postgres", func(t *testing.T) {
		dsn := testDSN(t)
		var db *postgres.DB
		t.Cleanup(func() { db.Close() })
		contract(t, func() uplinkStore {
			if db != nil {
				db.Close()
			}
			var err error
			if db, err = postgres.OpenDB(dsn); err != nil {
				t.Fatal(err)
			}
			return postgres.NewAdmissionStore(db)
		})
	})
}

func admit(t *testing.T, s uplinkStore, tenants ...string) {
	t.Helper()
	for _, tenant := range tenants {
		if err := s.GrandfatherIdentities(context.Background(), tenant, []string{"id"}); err != nil {
			t.Fatal(err)
		}
	}
}

func list(t *testing.T, s uplinkStore, tenant string, after int64, limit int) []admission.UplinkReceipt {
	t.Helper()
	rows, err := s.ListUplinkReceipts(context.Background(), tenant, after, limit)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func gapsAt(t *testing.T, s uplinkStore, tenant string, at time.Time) []admission.ReceiptGap {
	t.Helper()
	gaps, err := s.ReceiptGaps(context.Background(), tenant, at, at)
	if err != nil {
		t.Fatal(err)
	}
	return gaps
}

func TestAdmissionUplinkDeduplication(t *testing.T) {
	eachUplinkStore(t, func(t *testing.T, open func() uplinkStore) {
		ctx, at := context.Background(), time.Unix(1700000000, 123).UTC()
		s := open()
		if latest, err := s.LatestUplinkReceiptTime(ctx); err != nil || !latest.IsZero() {
			t.Fatalf("empty latest: %v %v", latest, err)
		}
		if _, err := s.RecordUplink(ctx, "a", "id", "x", "send", at); err == nil {
			t.Fatal("unadmitted identity accepted")
		}
		admit(t, s, "a", "b")
		record := func(tenant, exchange string, at time.Time, want bool) {
			t.Helper()
			fresh, err := s.RecordCompletedUplink(ctx, tenant, "id", exchange, "send", at)
			if err != nil || fresh != want {
				t.Fatalf("%s/%q at %v: fresh=%v want=%v err=%v", tenant, exchange, at, fresh, want, err)
			}
		}
		record("a", "x", at, true)
		record("a", "x", at.Add(time.Second), false)
		record("b", "x", at, true)
		s = open()
		record("a", "x", at.Add(admission.ReceiptDedupWindow-1), false)
		record("a", "x", at.Add(admission.ReceiptDedupWindow), true)
		record("a", "", at, true)
		record("a", "", at, true)
		if len(list(t, s, "a", 0, 10)) != 4 || len(list(t, s, "b", 0, 10)) != 1 {
			t.Fatal("unexpected receipt count")
		}
		if latest, err := s.LatestUplinkReceiptTime(ctx); err != nil || !latest.Equal(at.Add(admission.ReceiptDedupWindow)) {
			t.Fatalf("latest: %v %v", latest, err)
		}
		if seen, err := s.HasUplink(ctx, "a", "id", "", at); err != nil || seen {
			t.Fatalf("empty exchange seen: %v %v", seen, err)
		}
		for _, bad := range []struct {
			tenant, identity, operation string
			bytes                       int
		}{{"", "id", "send", 0}, {"a", "", "send", 0}, {"a", "id", "read", 0}, {"a", "id", "send", -1}} {
			if _, err := s.RecordCompletedUplinkBytes(ctx, bad.tenant, bad.identity, "bad", bad.operation, at, time.Time{}, bad.bytes); err == nil {
				t.Fatalf("invalid receipt accepted: %+v", bad)
			}
		}
	})
}

func TestAdmissionUplinkUpgrade(t *testing.T) {
	eachUplinkStore(t, func(t *testing.T, open func() uplinkStore) {
		ctx, first := context.Background(), time.Unix(1700000000, 0).UTC()
		attempt := first.Add(200 * time.Second)
		s := open()
		admit(t, s, "a")
		for _, exchange := range []string{"one", "two"} {
			if fresh, err := s.RecordUplink(ctx, "a", "id", exchange, "notify", first); err != nil || !fresh {
				t.Fatalf("accept: %v %v", fresh, err)
			}
		}
		if seen, err := s.HasUplink(ctx, "a", "id", "one", first); err != nil || seen {
			t.Fatalf("acceptance is not completion: %v %v", seen, err)
		}
		before := list(t, s, "a", 0, 10)
		if fresh, err := s.RecordCompletedUplinkBytes(ctx, "a", "id", "one", "notify", attempt, first, 42); err != nil || !fresh {
			t.Fatalf("upgrade: %v %v", fresh, err)
		}
		if fresh, err := s.RecordCompletedUplink(ctx, "a", "id", "two", "notify", attempt); err != nil || !fresh {
			t.Fatalf("plain upgrade: %v %v", fresh, err)
		}
		s = open()
		// Upgrades keep the public ID but move past any cursor already read.
		after := list(t, s, "a", before[1].ID, 10)
		if len(after) != 2 || after[0].ReceiptID == "" || after[0].ReceiptID == before[1].ReceiptID ||
			after[0].ReceiptID != before[0].ReceiptID || after[1].ReceiptID != before[1].ReceiptID {
			t.Fatalf("upgrade order: before=%+v after=%+v", before, after)
		}
		if got := after[0]; got.Kind != "effect_completed" || !got.AcceptedAt.Equal(attempt) || got.PayloadBytes != 42 || got.Endpoint != nil {
			t.Fatalf("upgraded receipt: %+v", got)
		}
		if !after[1].AcceptedAt.Equal(first) {
			t.Fatalf("plain upgrade moved acceptance: %+v", after[1])
		}
		for id, want := range map[int64]bool{before[0].ID: true, after[0].ID: false} {
			moved, err := s.UplinkUpgradeCursorKnown(ctx, "a", id)
			if err != nil || moved != want {
				t.Fatalf("upgrade cursor %d: %v %v", id, moved, err)
			}
			known, err := s.UplinkCursorKnown(ctx, "a", id)
			if err != nil || known == want {
				t.Fatalf("cursor %d: %v %v", id, known, err)
			}
		}
		if moved, err := s.UplinkUpgradeCursorKnown(ctx, "b", before[0].ID); err != nil || moved {
			t.Fatalf("cursor leaked across tenants: %v %v", moved, err)
		}
		for offset, want := range map[time.Duration]bool{admission.ReceiptDedupWindow - 1: true, admission.ReceiptDedupWindow: false} {
			if seen, err := s.HasUplink(ctx, "a", "id", "one", first.Add(offset)); err != nil || seen != want {
				t.Fatalf("first-acceptance expiry at %v: %v %v", offset, seen, err)
			}
		}
	})
}

func TestAdmissionUplinkPagingAndPrune(t *testing.T) {
	eachUplinkStore(t, func(t *testing.T, open func() uplinkStore) {
		ctx := context.Background()
		s := open()
		admit(t, s, "a", "b")
		if _, floor, err := s.PruneUplinkReceipts(ctx, "b", 100); err != nil || floor != 0 {
			t.Fatalf("empty store floor: %d %v", floor, err)
		}
		epoch, err := s.UplinkStreamEpoch(ctx)
		if err != nil || epoch == "" {
			t.Fatalf("epoch: %q %v", epoch, err)
		}
		for _, tenant := range []string{"a", "b", "a", "a"} {
			if _, err := s.RecordCompletedUplink(ctx, tenant, "id", "", "send", time.Now()); err != nil {
				t.Fatal(err)
			}
		}
		rows := list(t, s, "a", 0, 2)
		tail := list(t, s, "a", rows[1].ID, 2)
		if len(rows) != 2 || len(tail) != 1 || rows[0].ID >= rows[1].ID || rows[1].ID >= tail[0].ID {
			t.Fatalf("pages: %+v %+v", rows, tail)
		}
		for _, bad := range []struct {
			tenant string
			after  int64
			limit  int
		}{{"", 0, 1}, {"a", -1, 1}, {"a", 0, 0}, {"a", 0, 1001}} {
			if _, err := s.ListUplinkReceipts(ctx, bad.tenant, bad.after, bad.limit); err == nil {
				t.Fatalf("invalid page accepted: %+v", bad)
			}
		}
		prune := func(before, wantDeleted, wantFloor int64) {
			t.Helper()
			deleted, floor, err := s.PruneUplinkReceipts(ctx, "a", before)
			if err != nil || deleted != wantDeleted || floor != wantFloor {
				t.Fatalf("prune %d: deleted=%d floor=%d err=%v", before, deleted, floor, err)
			}
		}
		prune(rows[1].ID, 1, rows[1].ID-1)
		prune(1, 0, rows[1].ID-1)
		if err := s.SetUplinkRetentionFloor(ctx, "a", 0); err != nil {
			t.Fatal(err)
		}
		if floor, err := s.UplinkRetentionFloor(ctx, "a"); err != nil || floor != rows[1].ID-1 {
			t.Fatalf("floor moved back: %d %v", floor, err)
		}
		if floor, err := s.UplinkRetentionFloor(ctx, "b"); err != nil || floor != 0 || len(list(t, s, "b", 0, 10)) != 1 {
			t.Fatalf("prune crossed tenants: %d %v", floor, err)
		}
		// A far-future prune must not hide receipts that do not exist yet.
		prune(tail[0].ID+1000, 2, tail[0].ID)
		if s.SetUplinkRetentionFloor(ctx, "", 1) == nil || s.SetUplinkRetentionFloor(ctx, "a", -1) == nil {
			t.Fatal("invalid floor accepted")
		}
		if _, _, err := s.PruneUplinkReceipts(ctx, "a", -1); err == nil {
			t.Fatal("invalid prune accepted")
		}
		s = open()
		if _, err := s.RecordCompletedUplink(ctx, "a", "id", "", "send", time.Now()); err != nil {
			t.Fatal(err)
		}
		if next := list(t, s, "a", tail[0].ID, 10); len(next) != 1 {
			t.Fatalf("sequence reused after prune and reopen: %+v", next)
		}
		if again, err := s.UplinkStreamEpoch(ctx); err != nil || again != epoch {
			t.Fatalf("epoch changed: %q %v", again, err)
		}
	})
}

func TestAdmissionReceiptGaps(t *testing.T) {
	eachUplinkStore(t, func(t *testing.T, open func() uplinkStore) {
		ctx, from := context.Background(), time.Unix(1700000000, 0).UTC()
		to := from.Add(time.Minute)
		s := open()
		for i := 0; i < 2; i++ {
			if err := s.RecordReceiptGap(ctx, "a", from, to, "outage"); err != nil {
				t.Fatal(err)
			}
		}
		s = open()
		for _, at := range []time.Time{from, to} {
			if gaps := gapsAt(t, s, "a", at); len(gaps) != 1 || gaps[0] != (admission.ReceiptGap{From: from, To: to, Reason: "outage"}) {
				t.Fatalf("gap at %v: %+v", at, gaps)
			}
		}
		if len(gapsAt(t, s, "a", from.Add(-1))) != 0 || len(gapsAt(t, s, "a", to.Add(1))) != 0 || len(gapsAt(t, s, "b", from)) != 0 {
			t.Fatal("gap outside interval or tenant")
		}
		if s.RecordReceiptGap(ctx, "", from, to, "x") == nil || s.RecordReceiptGap(ctx, "a", to, from, "x") == nil ||
			s.RecordReceiptGap(ctx, "a", from, to, "") == nil || s.RecordReceiptGap(ctx, "a", time.Time{}, to, "x") == nil {
			t.Fatal("invalid gap accepted")
		}
		if _, err := s.ReceiptGaps(ctx, "a", to, from); err == nil {
			t.Fatal("invalid gap query accepted")
		}
	})
}

func TestAdmissionPendingReceiptGaps(t *testing.T) {
	eachUplinkStore(t, func(t *testing.T, open func() uplinkStore) {
		ctx, at := context.Background(), time.Now().UTC().Truncate(time.Microsecond)
		s := open()
		admit(t, s, "a", "b")
		run := openRun(t, s)
		for _, offset := range []time.Duration{time.Second, 0} {
			if err := s.MarkPendingReceiptGap(ctx, "a", at.Add(offset), at.Add(offset), "effect_failed"); err != nil {
				t.Fatal(err)
			}
		}
		want := admission.ReceiptGap{From: at, To: at.Add(time.Second), Reason: "effect_failed"}
		if gaps := gapsAt(t, s, "a", at); !s.HasPendingReceiptGaps() || len(gaps) != 1 || gaps[0] != want || len(gapsAt(t, s, "b", at)) != 0 {
			t.Fatalf("pending gap: %+v", gaps)
		}
		if err := run.CloseRunIfNoPending(ctx); err != admission.ErrReceiptRunBusy {
			t.Fatalf("closed with pending gap: %v", err)
		}
		// Any tenant's next receipt makes the pending gap durable.
		if _, err := s.RecordCompletedUplink(ctx, "b", "id", "", "send", at); err != nil {
			t.Fatal(err)
		}
		if s.HasPendingReceiptGaps() {
			t.Fatal("gap still pending after commit")
		}
		if err := run.CloseRun(ctx); err != nil {
			t.Fatal(err)
		}
		if gaps := gapsAt(t, open(), "a", at); len(gaps) != 1 || gaps[0] != want {
			t.Fatalf("durable gap: %+v", gaps)
		}
	})
}

func TestAdmissionReceiptRunSurvivesReopen(t *testing.T) {
	eachUplinkStore(t, func(t *testing.T, open func() uplinkStore) {
		ctx := context.Background()
		s := open()
		admit(t, s, "a")
		if s.AdvanceReceiptRun(ctx, time.Now()) == nil {
			t.Fatal("advanced without a run")
		}
		start := time.Now()
		openRun(t, s)
		past, future := start.Add(-time.Hour).UTC(), start.Add(time.Hour).UTC()
		if _, err := s.RecordUplink(ctx, "a", "id", "", "send", past); err == nil || s.HasPendingReceiptGaps() {
			t.Fatalf("receipt before run coverage: %v", err)
		}
		for _, at := range []time.Time{past, future} {
			if err := s.AdvanceReceiptRun(ctx, at); err != nil {
				t.Fatal(err)
			}
		}
		later := future.Add(time.Hour)
		if _, err := s.RecordUplink(ctx, "a", "id", "", "send", later); err != nil {
			t.Fatal(err)
		}
		s = open()
		run := openRun(t, s)
		for _, tenant := range []string{"a", "unseen"} {
			gaps := gapsAt(t, s, tenant, start)
			if len(gaps) != 1 || gaps[0] != (admission.ReceiptGap{From: past.Add(-admission.ReceiptDedupWindow), To: later, Reason: "unclean_shutdown"}) {
				t.Fatalf("%s recovered: %+v", tenant, gaps)
			}
		}
		beyond := later.Add(time.Hour)
		if err := s.AdvanceReceiptRun(ctx, beyond); err != nil {
			t.Fatal(err)
		}
		if err := run.CloseRun(ctx); err != nil {
			t.Fatal(err)
		}
		s = open()
		openRun(t, s)
		if gaps := gapsAt(t, s, "a", beyond); len(gaps) != 0 {
			t.Fatalf("clean close left a gap: %+v", gaps)
		}
	})
}

func TestAdmissionReceiptRunMinimumTimestamp(t *testing.T) {
	eachUplinkStore(t, func(t *testing.T, open func() uplinkStore) {
		s := open()
		openRun(t, s)
		minimum := time.Unix(0, -1<<63).UTC()
		if err := s.AdvanceReceiptRun(context.Background(), minimum); err != nil {
			t.Fatal(err)
		}
		s = open()
		openRun(t, s)
		if gaps := gapsAt(t, s, "a", minimum); len(gaps) != 1 || !gaps[0].From.Equal(minimum) {
			t.Fatalf("clamped recovery: %+v", gaps)
		}
	})
}

func TestAdmissionReceiptRunLifecycle(t *testing.T) {
	eachUplinkStore(t, func(t *testing.T, open func() uplinkStore) {
		ctx, at := context.Background(), time.Now().UTC()
		s := open()
		admit(t, s, "a")
		first := openRun(t, s)
		done, err := s.BeginReceiptEffect()
		if err != nil {
			t.Fatal(err)
		}
		if err := first.CloseRun(ctx); err != admission.ErrReceiptRunBusy {
			t.Fatalf("closed with effect in flight: %v", err)
		}
		if _, err := tryOpenRun(s); err != admission.ErrReceiptRunBusy {
			t.Fatalf("opened with effect in flight: %v", err)
		}
		done()
		if err := first.CloseRun(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := s.BeginReceiptEffect(); err == nil {
			t.Fatal("effect began after close")
		}
		if s.AdvanceReceiptRun(ctx, at) == nil || s.MarkPendingReceiptGap(ctx, "a", at, at, "late") == nil {
			t.Fatal("published after close")
		}
		if _, err := s.RecordUplink(ctx, "a", "id", "", "send", at); err == nil {
			t.Fatal("recorded after close")
		}
		openRun(t, s)
		if err := first.CloseRun(ctx); err != nil {
			t.Fatal(err)
		}
		if err := s.AdvanceReceiptRun(ctx, at); err != nil {
			t.Fatalf("stale close ended the next run: %v", err)
		}
	})
}
