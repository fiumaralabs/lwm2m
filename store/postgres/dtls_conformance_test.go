package postgres_test

import (
	"testing"

	"github.com/fiumaralabs/lwm2m/store/postgres"
	"github.com/fiumaralabs/lwm2m/store/storetest"
)

func TestDTLSConformance(t *testing.T) {
	for name, suite := range map[string]func(*testing.T, *postgres.DB){
		"BoundOwner": func(t *testing.T, db *postgres.DB) {
			storetest.DTLSBoundOwner(t, db.Devices(), db.Security(), db.DTLSSessions())
		},
		"Revocation": func(t *testing.T, db *postgres.DB) {
			storetest.DTLSRevocation(t, db.Devices(), db.Security(), db.DTLSSessions())
		},
		"StaleWrite": func(t *testing.T, db *postgres.DB) {
			storetest.DTLSStaleWrite(t, db.Devices(), db.Security(), db.DTLSSessions())
		},
	} {
		t.Run(name, func(t *testing.T) {
			db, err := postgres.OpenDB(testDSN(t))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			suite(t, db)
		})
	}
}
