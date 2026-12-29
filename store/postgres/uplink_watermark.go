package postgres

import (
	"context"
	"database/sql"
	"time"
)

// UplinkWatermark returns the coverage start and persisted low watermark.
func (s *Devices) UplinkWatermark(ctx context.Context) (time.Time, time.Time, error) {
	var start, mark int64
	err := s.db.QueryRowContext(ctx, `SELECT start_ns, watermark_ns FROM uplink_watermark WHERE id=1`).Scan(&start, &mark)
	if err == sql.ErrNoRows {
		return time.Time{}, time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	return time.Unix(0, start).UTC(), time.Unix(0, mark).UTC(), nil
}

// AdvanceUplinkWatermark atomically initializes or advances the watermark.
func (s *Devices) AdvanceUplinkWatermark(ctx context.Context, at time.Time) error {
	_, err := execReadCommitted(ctx, s.db, `INSERT INTO uplink_watermark(id,start_ns,watermark_ns) VALUES(1,$1,$1) ON CONFLICT(id) DO UPDATE SET watermark_ns=GREATEST(uplink_watermark.watermark_ns,excluded.watermark_ns)`, at.UnixNano())
	return err
}
