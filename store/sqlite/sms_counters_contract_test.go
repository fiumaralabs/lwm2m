package sqlite_test

import (
	"path/filepath"
	"testing"

	"github.com/fiumaralabs/lwm2m/store/sqlite"
	"github.com/fiumaralabs/lwm2m/store/storetest"
	"github.com/fiumaralabs/lwm2m/transport/sms"
)

func TestSMSCountersContract(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sms.db")
	storetest.SMSCounters(t, func(t *testing.T) (sms.CounterStore, func() error) {
		db, err := sqlite.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		return db, db.Close
	})
}
