package postgres

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/fiumaralabs/lwm2m/admission"
)

func validGapInterval(from, to time.Time) bool {
	return !from.IsZero() && !to.IsZero() && !to.Before(from) &&
		time.Unix(0, from.UnixNano()).Equal(from) && time.Unix(0, to.UnixNano()).Equal(to)
}

// addPendingGaps publishes a new snapshot without waiting for PostgreSQL.
func (s *AdmissionStore) addPendingGaps(in map[string]admission.ReceiptGap) {
	for {
		old := s.uplink.pendingGaps.Load()
		next := make(map[string]admission.ReceiptGap)
		if old != nil {
			for tenant, gap := range *old {
				next[tenant] = gap
			}
		}
		for tenant, gap := range in {
			if prior, ok := next[tenant]; ok {
				if prior.From.Before(gap.From) {
					gap.From = prior.From
				}
				if prior.To.After(gap.To) {
					gap.To = prior.To
				}
			}
			next[tenant] = gap
		}
		if s.uplink.pendingGaps.CompareAndSwap(old, &next) {
			return
		}
	}
}

func writePendingGaps(ctx context.Context, tx *sql.Tx, pending *map[string]admission.ReceiptGap) error {
	if pending == nil {
		return nil
	}
	for tenant, gap := range *pending {
		if _, err := tx.ExecContext(ctx, `INSERT INTO admission_receipt_gaps (tenant_id,from_ns,to_ns,reason) VALUES ($1,$2,$3,$4) ON CONFLICT DO NOTHING`, tenant, gap.From.UnixNano(), gap.To.UnixNano(), gap.Reason); err != nil {
			return err
		}
		if err := raiseRunHighWater(ctx, tx, gap.To.UnixNano()); err != nil {
			return err
		}
	}
	return nil
}

func (s *AdmissionStore) flushPendingGaps(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	for {
		pending := s.uplink.pendingGaps.Load()
		if pending == nil {
			return nil
		}
		if err := s.flushGaps(ctx, pending); err != nil {
			return err
		}
		s.uplink.pendingGaps.CompareAndSwap(pending, nil)
	}
}

func (s *AdmissionStore) flushGaps(ctx context.Context, pending *map[string]admission.ReceiptGap) error {
	tx, err := beginReadCommitted(ctx, s.db)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = lockUplinkStream(ctx, tx); err != nil {
		return err
	}
	if err = writePendingGaps(ctx, tx, pending); err != nil {
		return err
	}
	return tx.Commit()
}

// RecordReceiptGap stores a tenant-scoped gap idempotently.
func (s *AdmissionStore) RecordReceiptGap(ctx context.Context, tenant string, from, to time.Time, reason string) error {
	if tenant == "" || reason == "" || !validGapInterval(from, to) {
		return errors.New("admission: invalid receipt gap")
	}
	_, err := execReadCommitted(ctx, s.db, `INSERT INTO admission_receipt_gaps (tenant_id,from_ns,to_ns,reason) VALUES ($1,$2,$3,$4) ON CONFLICT DO NOTHING`, tenant, from.UnixNano(), to.UnixNano(), reason)
	return err
}

// ReceiptGaps returns tenant and run-wide gaps overlapping the inclusive interval.
func (s *AdmissionStore) ReceiptGaps(ctx context.Context, tenant string, from, to time.Time) ([]admission.ReceiptGap, error) {
	if tenant == "" || !validGapInterval(from, to) {
		return nil, errors.New("admission: invalid receipt gap query")
	}
	// Read snapshots on both sides of the query: a gap may move from memory
	// to the database, or be published, while it runs.
	before := s.uplink.pendingGaps.Load()
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT from_ns,to_ns,reason FROM admission_receipt_gaps WHERE tenant_id IN ($1,'') AND from_ns<=$2 AND to_ns>=$3`, tenant, to.UnixNano(), from.UnixNano())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	gaps := make([]admission.ReceiptGap, 0)
	for rows.Next() {
		var start, end int64
		var gap admission.ReceiptGap
		if err = rows.Scan(&start, &end, &gap.Reason); err != nil {
			return nil, err
		}
		gap.From, gap.To = time.Unix(0, start).UTC(), time.Unix(0, end).UTC()
		gaps = append(gaps, gap)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	compare := func(a, b admission.ReceiptGap) int {
		if c := a.From.Compare(b.From); c != 0 {
			return c
		}
		if c := a.To.Compare(b.To); c != 0 {
			return c
		}
		return strings.Compare(a.Reason, b.Reason)
	}
	for _, pending := range []*map[string]admission.ReceiptGap{before, s.uplink.pendingGaps.Load()} {
		if pending == nil {
			continue
		}
		if gap, ok := (*pending)[tenant]; ok && !gap.From.After(to) && !gap.To.Before(from) {
			gaps = append(gaps, gap)
		}
	}
	slices.SortFunc(gaps, compare)
	return slices.CompactFunc(gaps, func(a, b admission.ReceiptGap) bool { return compare(a, b) == 0 }), nil
}

// HasPendingReceiptGaps reports failures not yet durably recorded.
func (s *AdmissionStore) HasPendingReceiptGaps() bool { return s.uplink.pendingGaps.Load() != nil }

// MarkPendingReceiptGap immediately publishes a potentially incomplete interval.
func (s *AdmissionStore) MarkPendingReceiptGap(ctx context.Context, tenant string, from, to time.Time, reason string) error {
	if tenant == "" || reason == "" || !validGapInterval(from, to) {
		return errors.New("admission: invalid receipt gap")
	}
	done, err := s.BeginReceiptEffect()
	if err != nil {
		return err
	}
	defer done()
	// Publication remains visible even if the bounded lock wait fails.
	s.addPendingGaps(map[string]admission.ReceiptGap{tenant: {From: from, To: to, Reason: reason}})
	return s.AdvanceReceiptRun(ctx, to)
}
