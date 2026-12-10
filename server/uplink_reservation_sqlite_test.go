package server

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/admission"
)

type sqliteReservationStore struct {
	Store
	*admission.SQLiteBindingStore
}

func TestUplinkReservationSQLiteInitialFailure(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	bindings, err := admission.NewSQLiteBindingStoreDB(db)
	if err != nil {
		t.Fatal(err)
	}
	run, err := bindings.OpenRun(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TRIGGER reservation_fault BEFORE UPDATE OF high_water_ns ON admission_receipt_runs BEGIN SELECT RAISE(FAIL, 'fault'); END`); err != nil {
		t.Fatal(err)
	}
	now := run.Floor().Add(time.Second)
	s := New(Config{Store: &sqliteReservationStore{Store: NewMemoryStore(), SQLiteBindingStore: bindings}, Now: func() time.Time { return now }, UplinkClockFloor: run.Floor()})
	at, done := s.beginUplink()
	done()
	if !at.Equal(run.Floor()) {
		t.Fatalf("timestamp %v, want initial bound %v", at, run.Floor())
	}
	s.Close()
	if _, err := db.Exec(`DROP TRIGGER reservation_fault`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	bindings, err = admission.NewSQLiteBindingStoreDB(db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bindings.OpenRun(ctx); err != nil {
		t.Fatal(err)
	}
	gaps, err := bindings.ReceiptGaps(ctx, "default", at, at)
	if err != nil || len(gaps) == 0 {
		t.Fatalf("timestamp %v not covered: %v %v", at, gaps, err)
	}
}

func TestUnbackedFloorInitialReservationFailure(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	bindings, err := admission.NewSQLiteBindingStoreDB(db)
	if err != nil {
		t.Fatal(err)
	}
	run, err := bindings.OpenRun(ctx)
	if err != nil {
		t.Fatal(err)
	}
	bound := run.Floor()
	if _, err := db.Exec(`CREATE TRIGGER reservation_fault BEFORE UPDATE OF high_water_ns ON admission_receipt_runs BEGIN SELECT RAISE(FAIL, 'fault'); END`); err != nil {
		t.Fatal(err)
	}
	floor := bound.Add(time.Hour)
	s := New(Config{Store: &sqliteReservationStore{Store: NewMemoryStore(), SQLiteBindingStore: bindings}, Now: func() time.Time { return floor }, UplinkClockFloor: floor})
	at, done := s.beginUplink()
	done()
	if at.After(bound) {
		t.Errorf("issued timestamp %v exceeds durable bound %v", at, bound)
	}
	s.Close()
	if _, err := db.Exec(`DROP TRIGGER reservation_fault`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	bindings, err = admission.NewSQLiteBindingStoreDB(db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bindings.OpenRun(ctx); err != nil {
		t.Fatal(err)
	}
	gaps, err := bindings.ReceiptGaps(ctx, "default", at, at)
	if err != nil || len(gaps) == 0 {
		t.Errorf("timestamp %v not covered: %v %v", at, gaps, err)
	}
	gaps, err = bindings.ReceiptGaps(ctx, "default", floor, floor)
	if err != nil || len(gaps) == 0 {
		t.Errorf("unbacked floor %v not covered: %v %v", floor, gaps, err)
	}
}

func TestUplinkReservationSQLiteRestart(t *testing.T) {
	for _, fault := range []bool{false, true} {
		name := "normal"
		if fault {
			name = "write-fault"
		}
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			path := filepath.Join(t.TempDir(), "state.db")
			db, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			bindings, err := admission.NewSQLiteBindingStoreDB(db)
			if err != nil {
				t.Fatal(err)
			}
			run, err := bindings.OpenRun(ctx)
			if err != nil {
				t.Fatal(err)
			}
			now := run.Floor().Add(time.Second)
			store := &sqliteReservationStore{Store: NewMemoryStore(), SQLiteBindingStore: bindings}
			s := New(Config{Store: store, Now: func() time.Time { return now }, UplinkClockFloor: run.Floor()})
			first, done := s.beginUplink()
			done()
			// Move beyond the initial ahead reservation, then fail its renewal if requested.
			now = now.Add(10 * time.Minute)
			if fault {
				if _, err := db.Exec(`CREATE TRIGGER reservation_fault BEFORE UPDATE OF high_water_ns ON admission_receipt_runs BEGIN SELECT RAISE(FAIL, 'fault'); END`); err != nil {
					t.Fatal(err)
				}
			}
			second, done := s.beginUplink()
			done()
			if fault && !second.Equal(first.Add(5*time.Minute)) {
				t.Fatalf("degraded timestamp %v, want %v", second, first.Add(5*time.Minute))
			}
			if !fault && !second.Equal(now) {
				t.Fatalf("timestamp %v, want %v", second, now)
			}
			s.Close()
			if fault {
				if _, err := db.Exec(`DROP TRIGGER reservation_fault`); err != nil {
					t.Fatal(err)
				}
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			db, err = sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			bindings, err = admission.NewSQLiteBindingStoreDB(db)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := bindings.OpenRun(ctx); err != nil {
				t.Fatal(err)
			}
			for _, at := range []time.Time{first, second} {
				gaps, err := bindings.ReceiptGaps(ctx, "default", at, at)
				if err != nil || len(gaps) == 0 {
					t.Fatalf("timestamp %v not covered: %v %v", at, gaps, err)
				}
			}
		})
	}
}
