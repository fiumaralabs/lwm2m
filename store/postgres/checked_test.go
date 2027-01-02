package postgres_test

import (
	"testing"

	"github.com/fiumaralabs/lwm2m/store/postgres"
	"github.com/fiumaralabs/lwm2m/store/storetest"
)

func TestCheckedLookups(t *testing.T) {
	db, err := postgres.OpenDB(testDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	storetest.CheckedLookups(t, db.OSCORECredentials(), db.Webhooks(), db.Devices().TrustAnchors(0), db.Close)
}
