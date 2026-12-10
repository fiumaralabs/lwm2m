package admission

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestReceiptRunRestartFloorExcludesReservation(t *testing.T) {
	ctx := context.Background()
	s, err := OpenSQLiteBindingStore(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	run, err := s.OpenRun(ctx)
	if err != nil {
		t.Fatal(err)
	}
	start := run.Floor().Add(time.Hour)
	if _, err := s.db.ExecContext(ctx, `UPDATE admission_receipt_runs SET started_ns=? WHERE closed=0`, start.UnixNano()); err != nil {
		t.Fatal(err)
	}
	reserved := start.Add(5 * time.Minute)
	if _, err := s.ReserveUplinkTime(reserved); err != nil {
		t.Fatal(err)
	}
	next, err := s.OpenRun(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !next.Floor().Equal(start) {
		t.Fatalf("issuance floor=%v, want recovered start %v", next.Floor(), start)
	}
	gaps, err := s.ReceiptGaps(ctx, "tenant", reserved, reserved)
	if err != nil || len(gaps) == 0 {
		t.Fatalf("reservation not covered: gaps=%v err=%v", gaps, err)
	}
}
