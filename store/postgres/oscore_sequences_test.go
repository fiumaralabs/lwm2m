package postgres_test

import (
	"testing"

	"github.com/fiumaralabs/lwm2m/security/oscore"
	"github.com/fiumaralabs/lwm2m/store/postgres"
	"github.com/fiumaralabs/lwm2m/store/storetest"
)

func oscoreSequences(t *testing.T, db *postgres.DB) oscore.SequenceStore {
	t.Helper()
	p, ok := any(db).(interface{ OSCORESequences() oscore.SequenceStore })
	if !ok {
		t.Fatal("PostgreSQL OSCORE sequence store not implemented")
	}
	return p.OSCORESequences()
}

func TestOSCORESequencesContract(t *testing.T) {
	dsn := testDSN(t)
	storetest.OSCORESequences(t, func(t *testing.T) oscore.SequenceStore {
		db, err := postgres.OpenDB(dsn)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		return oscoreSequences(t, db)
	})
}

func TestOSCORESequencesReopen(t *testing.T) {
	dsn := testDSN(t)
	db, err := postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	key := [32]byte{9}
	n, err := oscoreSequences(t, db).ReserveSequence(key, 5)
	if err != nil || n != 0 {
		t.Fatalf("first reservation: %d %v", n, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	n, err = oscoreSequences(t, db).ReserveSequence(key, 3)
	if err != nil || n != 5 {
		t.Fatalf("reservation after reopen: %d %v", n, err)
	}
}
