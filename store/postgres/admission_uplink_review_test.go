package postgres_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/admission"
)

// An uncommitted receipt already owns an allocated ID. A prune that does not
// wait for it would raise the floor past a receipt that then commits unseen.
func TestAdmissionUplinkPruneWaitsForInFlightReceipt(t *testing.T) {
	writer, pruner, raw := openUplinkPair(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	mustExec(t, raw, `CREATE FUNCTION hold() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN PERFORM pg_advisory_xact_lock(954); RETURN NEW; END $$`)
	mustExec(t, raw, `CREATE TRIGGER hold AFTER INSERT ON admission_uplink_receipts FOR EACH ROW EXECUTE FUNCTION hold()`)
	gate, err := raw.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer gate.Rollback()
	mustExec(t, gate, `SELECT pg_advisory_xact_lock(954)`)

	written := make(chan error, 1)
	go func() {
		_, err := writer.RecordCompletedUplink(ctx, "a", "id", "", "send", time.Now())
		written <- err
	}()
	waitBlockedBy(t, gate) // the receipt is inserted but not committed

	var deleted, floor int64
	pruned := make(chan error, 1)
	go func() {
		var err error
		deleted, floor, err = pruner.PruneUplinkReceipts(ctx, "a", 1000)
		pruned <- err
	}()
	// Release the writer once the prune queues behind it, or has wrongly finished.
	if err := waitBlocked(ctx, raw, pruned, 2, `pid IN (SELECT pid FROM pg_stat_activity WHERE datname=current_database())`); err != nil {
		t.Fatal(err)
	}
	if err := gate.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-written; err != nil {
		t.Fatal(err)
	}
	if err := <-pruned; err != nil {
		t.Fatal(err)
	}
	for _, r := range list(t, pruner, "a", 0, 10) {
		if r.ID <= floor {
			t.Fatalf("committed receipt %d is hidden below floor %d", r.ID, floor)
		}
	}
	if deleted != 1 {
		t.Fatalf("prune missed the in-flight receipt: deleted=%d floor=%d", deleted, floor)
	}
}

func TestAdmissionUplinkUpgradePicksNewestAcceptance(t *testing.T) {
	eachUplinkStore(t, func(t *testing.T, open func() uplinkStore) {
		ctx, first := context.Background(), time.Unix(1700000000, 0).UTC()
		s := open()
		admit(t, s, "a")
		// One window apart, the second acceptance is not a duplicate.
		for _, at := range []time.Time{first, first.Add(admission.ReceiptDedupWindow)} {
			if fresh, err := s.RecordUplink(ctx, "a", "id", "x", "notify", at); err != nil || !fresh {
				t.Fatalf("accept at %v: %v %v", at, fresh, err)
			}
		}
		before := list(t, s, "a", 0, 10)
		// Just inside the first window, both acceptances can be upgraded.
		if fresh, err := s.RecordCompletedUplink(ctx, "a", "id", "x", "notify", first.Add(admission.ReceiptDedupWindow-1)); err != nil || !fresh {
			t.Fatalf("complete: %v %v", fresh, err)
		}
		after := list(t, s, "a", 0, 10)
		if len(before) != 2 || len(after) != 2 ||
			after[0] != before[0] ||
			after[1].ReceiptID != before[1].ReceiptID || after[1].Kind != "effect_completed" {
			t.Fatalf("newest acceptance was not the one upgraded: before=%+v after=%+v", before, after)
		}
	})
}

func TestAdmissionUplinkUpgradeWindowEdge(t *testing.T) {
	for _, tc := range []struct {
		name  string
		after time.Duration
		kinds []string
	}{
		{"last instant inside", admission.ReceiptDedupWindow - 1, []string{"effect_completed"}},
		{"exact edge", admission.ReceiptDedupWindow, []string{"existing_admission", "effect_completed"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			eachUplinkStore(t, func(t *testing.T, open func() uplinkStore) {
				ctx, first := context.Background(), time.Unix(1700000000, 0).UTC()
				s := open()
				admit(t, s, "a")
				if fresh, err := s.RecordUplink(ctx, "a", "id", "x", "notify", first); err != nil || !fresh {
					t.Fatalf("accept: %v %v", fresh, err)
				}
				if fresh, err := s.RecordCompletedUplink(ctx, "a", "id", "x", "notify", first.Add(tc.after)); err != nil || !fresh {
					t.Fatalf("complete: %v %v", fresh, err)
				}
				rows := list(t, s, "a", 0, 10)
				if len(rows) != len(tc.kinds) {
					t.Fatalf("receipts: %+v, want kinds %v", rows, tc.kinds)
				}
				for i, kind := range tc.kinds {
					if rows[i].Kind != kind {
						t.Fatalf("receipt %d: %+v, want kind %s", i, rows[i], kind)
					}
				}
			})
		})
	}
}

// Persisting a pending gap must extend the run's high-water mark to the end of
// the gap, so recovery after a crash covers the time of the failed write.
func TestAdmissionPendingGapRaisesRunHighWater(t *testing.T) {
	eachUplinkStore(t, func(t *testing.T, open func() uplinkStore) {
		ctx, now := context.Background(), time.Now().UTC()
		failedAt := now.Add(time.Hour)
		s := open()
		admit(t, s, "a", "b")
		openRun(t, s)
		// A canceled write publishes its gap in memory without advancing the run.
		canceled, cancel := context.WithCancel(ctx)
		cancel()
		if _, err := s.RecordUplink(canceled, "a", "id", "", "send", failedAt); !errors.Is(err, context.Canceled) || !s.HasPendingReceiptGaps() {
			t.Fatalf("canceled write: %v", err)
		}
		// The next receipt is earlier, so only the gap can raise the mark.
		if _, err := s.RecordUplink(ctx, "b", "id", "", "send", now); err != nil || s.HasPendingReceiptGaps() {
			t.Fatalf("persist gap: %v", err)
		}
		s = open()
		openRun(t, s)
		gaps := gapsAt(t, s, "b", failedAt)
		if len(gaps) != 1 || gaps[0].Reason != "unclean_shutdown" || !gaps[0].To.Equal(failedAt) {
			t.Fatalf("recovery stopped before the persisted gap: %+v", gaps)
		}
	})
}
