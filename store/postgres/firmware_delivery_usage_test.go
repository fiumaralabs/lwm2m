package postgres_test

import (
	"path/filepath"
	"reflect"
	"testing"

	"github.com/fiumaralabs/lwm2m/apiv1"
	"github.com/fiumaralabs/lwm2m/store/postgres"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
)

func TestFirmwareDeliveryUsage(t *testing.T) {
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) {
			var open func() (apiv1.FirmwareDeliveryStore, func() error)
			if backend == "sqlite" {
				path := filepath.Join(t.TempDir(), "usage.db")
				open = func() (apiv1.FirmwareDeliveryStore, func() error) {
					db, err := sqlite.Open(path)
					if err != nil {
						t.Fatal(err)
					}
					return db.Firmware(), db.Close
				}
			} else {
				if _, ok := any((*postgres.Firmware)(nil)).(apiv1.FirmwareDeliveryStore); !ok {
					t.Fatal("PostgreSQL Firmware does not implement FirmwareDeliveryStore")
				}
				dsn := testDSN(t)
				open = func() (apiv1.FirmwareDeliveryStore, func() error) {
					db, err := postgres.OpenDB(dsn)
					if err != nil {
						t.Fatal(err)
					}
					return any(db.Firmware()).(apiv1.FirmwareDeliveryStore), db.Close
				}
			}
			s, closeDB := open()
			s.AddFirmwareDelivery("a", "2026-01-01", 10)
			s.AddFirmwareDelivery("a", "2026-01-01", 7)
			s.AddFirmwareDelivery("a", "2026-01-02", 3)
			s.AddFirmwareDelivery("b", "2026-01-01", 99)
			check := func(tenant string, want map[string]int64) {
				t.Helper()
				if got := s.FirmwareDelivery(tenant); !reflect.DeepEqual(got, want) {
					t.Fatalf("tenant %s: got %v, want %v", tenant, got, want)
				}
			}
			check("a", map[string]int64{"2026-01-01": 17, "2026-01-02": 3})
			check("b", map[string]int64{"2026-01-01": 99})
			if err := closeDB(); err != nil {
				t.Fatal(err)
			}
			s, closeDB = open()
			defer func() {
				if err := closeDB(); err != nil {
					t.Error(err)
				}
			}()
			check("a", map[string]int64{"2026-01-01": 17, "2026-01-02": 3})
			check("b", map[string]int64{"2026-01-01": 99})
			s.DeleteFirmwareDelivery("a")
			check("a", map[string]int64{})
			check("b", map[string]int64{"2026-01-01": 99})
		})
	}
}
