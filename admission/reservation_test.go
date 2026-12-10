package admission

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestReservationSurvivesWriteFailureAndRestart(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "admission.db")
	s, err := OpenSQLiteBindingStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.OpenRun(ctx); err != nil {
		t.Fatal(err)
	}
	reserve, ok := any(s).(interface {
		ReserveUplinkTime(time.Time) (time.Time, error)
	})
	if !ok {
		t.Fatal("store cannot reserve uplink time")
	}
	accepted := time.Now().Add(time.Hour).Round(0)
	bound, err := reserve.ReserveUplinkTime(accepted.Add(time.Minute))
	if err != nil || bound.Before(accepted) {
		t.Fatalf("reservation: %v %v", bound, err)
	}
	if _, err = s.db.Exec(`CREATE TRIGGER reservation_fault BEFORE UPDATE OF high_water_ns ON admission_receipt_runs BEGIN SELECT RAISE(FAIL, 'fault'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err = reserve.ReserveUplinkTime(bound.Add(time.Hour)); err == nil {
		t.Fatal("reservation fault was not reported")
	}
	if _, err = s.db.Exec(`DROP TRIGGER reservation_fault`); err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = OpenSQLiteBindingStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err = s.OpenRun(ctx); err != nil {
		t.Fatal(err)
	}
	gaps, err := s.ReceiptGaps(ctx, "default", accepted, bound)
	if err != nil || len(gaps) == 0 || gaps[0].To.Before(bound) {
		t.Fatalf("recovered gaps %v, error %v, bound %v", gaps, err, bound)
	}
}
