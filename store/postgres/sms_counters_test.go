package postgres_test

import (
	"testing"

	"github.com/fiumaralabs/lwm2m/store/postgres"
	"github.com/fiumaralabs/lwm2m/store/storetest"
	"github.com/fiumaralabs/lwm2m/transport/sms"
)

func TestSMSCountersContract(t *testing.T) {
	dsn := testDSN(t)
	storetest.SMSCounters(t, func(t *testing.T) (sms.CounterStore, func() error) {
		db, err := postgres.OpenDB(dsn)
		if err != nil {
			t.Fatal(err)
		}
		s, ok := any(db.Devices()).(sms.CounterStore)
		if !ok {
			db.Close()
			t.Fatal("PostgreSQL SMS counter store not implemented")
		}
		return s, db.Close
	})
}
