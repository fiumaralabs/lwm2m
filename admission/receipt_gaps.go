package admission

import (
	"context"
	"database/sql"
	"errors"
	"sort"
	"time"
)

// ReceiptGap denotes an inclusive interval for which receipts may be incomplete.
type ReceiptGap struct {
	From   time.Time
	To     time.Time
	Reason string
}

func migrateReceiptGaps(db *sql.DB) error {
	_, err := db.Exec(`CREATE TABLE IF NOT EXISTS admission_receipt_gaps (
 tenant_id TEXT NOT NULL, from_ns INTEGER NOT NULL, to_ns INTEGER NOT NULL,
 reason TEXT NOT NULL, PRIMARY KEY (tenant_id, from_ns, to_ns, reason),
 CHECK (from_ns <= to_ns))`)
	return err
}

func validGapInterval(from, to time.Time) bool {
	return !from.IsZero() && !to.IsZero() && !to.Before(from) &&
		time.Unix(0, from.UnixNano()).Equal(from) && time.Unix(0, to.UnixNano()).Equal(to)
}

// RecordReceiptGap stores a tenant-scoped gap idempotently.
func (s *SQLiteBindingStore) RecordReceiptGap(ctx context.Context, tenant string, from, to time.Time, reason string) error {
	if tenant == "" || reason == "" || !validGapInterval(from, to) {
		return errors.New("admission: invalid receipt gap")
	}
	_, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO admission_receipt_gaps(tenant_id,from_ns,to_ns,reason) VALUES(?,?,?,?)`, tenant, from.UnixNano(), to.UnixNano(), reason)
	return err
}

// ReceiptGaps returns tenant and run-wide gaps overlapping the inclusive interval.
func (s *SQLiteBindingStore) ReceiptGaps(ctx context.Context, tenant string, from, to time.Time) ([]ReceiptGap, error) {
	if tenant == "" || !validGapInterval(from, to) {
		return nil, errors.New("admission: invalid receipt gap query")
	}
	before := s.pendingGaps.Load()
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT from_ns,to_ns,reason FROM admission_receipt_gaps WHERE (tenant_id=? OR tenant_id='') AND from_ns<=? AND to_ns>=? ORDER BY from_ns,to_ns,reason`, tenant, to.UnixNano(), from.UnixNano())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	gaps := make([]ReceiptGap, 0)
	for rows.Next() {
		var start, end int64
		var gap ReceiptGap
		if err = rows.Scan(&start, &end, &gap.Reason); err != nil {
			return nil, err
		}
		gap.From, gap.To = time.Unix(0, start).UTC(), time.Unix(0, end).UTC()
		gaps = append(gaps, gap)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, snapshot := range []*gapSnapshot{before, s.pendingGaps.Load()} {
		if snapshot == nil {
			continue
		}
		gap, ok := snapshot.gaps[tenant]
		if !ok || gap.From.After(to) || gap.To.Before(from) {
			continue
		}
		found := false
		for _, existing := range gaps {
			if existing.From.Equal(gap.From) && existing.To.Equal(gap.To) && existing.Reason == gap.Reason {
				found = true
				break
			}
		}
		if !found {
			gaps = append(gaps, gap)
		}
	}
	sort.Slice(gaps, func(i, j int) bool {
		if !gaps[i].From.Equal(gaps[j].From) {
			return gaps[i].From.Before(gaps[j].From)
		}
		if !gaps[i].To.Equal(gaps[j].To) {
			return gaps[i].To.Before(gaps[j].To)
		}
		return gaps[i].Reason < gaps[j].Reason
	})
	return gaps, nil
}

// HasPendingReceiptGaps reports failures not yet durably recorded.
func (s *SQLiteBindingStore) HasPendingReceiptGaps() bool { return s.pendingGaps.Load() != nil }

// MarkPendingReceiptGap immediately publishes a potentially incomplete interval.
func (s *SQLiteBindingStore) MarkPendingReceiptGap(tenant string, from, to time.Time, reason string) error {
	if tenant == "" || reason == "" || !validGapInterval(from, to) {
		return errors.New("admission: invalid receipt gap")
	}
	s.addPendingGaps(map[string]ReceiptGap{tenant: {From: from, To: to, Reason: reason}})
	// Retain fail-open semantics if the store is unavailable. The in-memory gap
	// remains visible, but cannot survive a crash unless this write succeeds.
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	_, _ = s.db.ExecContext(ctx, `UPDATE admission_receipt_runs SET high_water_ns=? WHERE closed=0 AND high_water_ns<?`, to.UnixNano(), to.UnixNano())
	return nil
}
