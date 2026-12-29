package postgres_test

import (
	"github.com/fiumaralabs/lwm2m/apiv1"
	"github.com/fiumaralabs/lwm2m/store/postgres"
	"github.com/fiumaralabs/lwm2m/store/storetest"
	"testing"
)

func trustAnchors(t *testing.T, db *postgres.DB) apiv1.TrustAnchorStore {
	t.Helper()
	p, ok := any(db.Devices()).(interface {
		TrustAnchors(int) apiv1.TrustAnchorStore
	})
	if !ok {
		t.Fatal("PostgreSQL trust anchor store not implemented")
	}
	return p.TrustAnchors(3)
}
func TestTrustAnchorsContract(t *testing.T) {
	dsn := testDSN(t)
	db, err := postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { db.Close() }()
	storetest.TrustAnchors(t, trustAnchors(t, db), func() apiv1.TrustAnchorStore {
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
		db, err = postgres.OpenDB(dsn)
		if err != nil {
			t.Fatal(err)
		}
		return trustAnchors(t, db)
	})
}
