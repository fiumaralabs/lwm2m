package postgres_test

import (
	"bytes"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/store"
	"github.com/fiumaralabs/lwm2m/store/postgres"
	"github.com/fiumaralabs/lwm2m/store/storetest"
)

func dtlsStore(t *testing.T, db *postgres.DB) store.DTLSSessionStore {
	t.Helper()
	p, ok := any(db).(interface{ DTLSSessions() store.DTLSSessionStore })
	if !ok {
		t.Fatal("PostgreSQL DTLS session store not implemented")
	}
	return p.DTLSSessions()
}

func TestDTLSSessionsReopen(t *testing.T) {
	dsn := testDSN(t)
	db, err := postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for _, e := range []store.DTLSSession{
		{ID: []byte("valid"), Secret: []byte("secret"), Identity: "psk:device", Expires: now.Add(time.Hour)},
		{ID: []byte("expired"), Secret: []byte("secret"), Identity: "x509:device", Expires: now.Add(-time.Second)},
	} {
		if err := dtlsStore(t, db).Set(e); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	got, ok, err := dtlsStore(t, db).Get([]byte("valid"), now)
	if err != nil || !ok || !bytes.Equal(got.Secret, []byte("secret")) || got.Identity != "psk:device" || !got.Expires.Equal(now.Add(time.Hour)) {
		t.Fatalf("reopen valid: got=%+v ok=%v err=%v", got, ok, err)
	}
	if _, ok, err := dtlsStore(t, db).Get([]byte("expired"), now); err != nil || ok {
		t.Fatalf("reopen expired: ok=%v err=%v", ok, err)
	}
}

func TestDTLSSessionsDeleteIdentity(t *testing.T) {
	db, err := postgres.OpenDB(testDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := dtlsStore(t, db)
	now := time.Now()
	identities := []string{"psk:device", "psk:device", "x509:device", "psk:device-other"}
	for i, identity := range identities {
		e := store.DTLSSession{ID: []byte{byte(i + 1)}, Secret: []byte("secret"), Identity: identity, Expires: now.Add(time.Hour)}
		if err := s.Set(e); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.DeleteIdentity("psk:device"); err != nil {
		t.Fatal(err)
	}
	for i := range identities {
		_, ok, err := s.Get([]byte{byte(i + 1)}, now)
		if err != nil || ok != (i >= 2) {
			t.Fatalf("id %d: ok=%v err=%v", i+1, ok, err)
		}
	}
	if err := s.DeleteIdentity("x509:device"); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := s.Get([]byte{3}, now); err != nil || ok {
		t.Fatalf("x509: ok=%v err=%v", ok, err)
	}
	if _, ok, err := s.Get([]byte{4}, now); err != nil || !ok {
		t.Fatalf("other: ok=%v err=%v", ok, err)
	}
}

func TestDTLSSessionsContract(t *testing.T) {
	db, err := postgres.OpenDB(testDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	storetest.DTLSSessions(t, func() store.DTLSSessionStore { return dtlsStore(t, db) })
}
