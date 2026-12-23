package postgres_test

import (
	"testing"

	"github.com/fiumaralabs/lwm2m/store/postgres"
	"github.com/fiumaralabs/lwm2m/store/storetest"
)

func TestDTLSRevocation(t *testing.T) {
	db, err := postgres.OpenDB(testDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	storetest.DTLSRevocation(t, db.Devices(), db.Security(), db.DTLSSessions())
}
