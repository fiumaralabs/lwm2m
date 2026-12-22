package postgres_test

import (
	"bytes"
	"errors"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store/postgres"
)

func TestSecurityStoreContract(t *testing.T) {
	t.Run("postgres", func(t *testing.T) {
		db, err := postgres.OpenDB(testDSN(t))
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		s := db.Security()
		a := server.SecurityInfo{Endpoint: "a", PSKIdentity: "old", PSKKey: []byte{1, 2, 3}, UpdatedAt: time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)}
		b := server.SecurityInfo{Endpoint: "b", X509: true}
		for _, v := range []server.SecurityInfo{b, a} {
			if err := s.Put(v); err != nil {
				t.Fatal(err)
			}
		}
		got, ok := s.ByEndpoint("a")
		if !ok || got.Endpoint != a.Endpoint || got.PSKIdentity != a.PSKIdentity || !bytes.Equal(got.PSKKey, a.PSKKey) {
			t.Fatal("endpoint lookup mismatch")
		}
		if got.UpdatedAt.IsZero() || got.UpdatedAt.Equal(a.UpdatedAt) || got.UpdatedAt.Location() != time.UTC {
			t.Fatal("missing UTC updatedAt")
		}
		first := got.UpdatedAt
		got.PSKKey[0] = 9
		got, ok = s.ByPSKIdentity("old")
		if !ok || got.Endpoint != "a" || !bytes.Equal(got.PSKKey, a.PSKKey) {
			t.Fatal("identity lookup mismatch or aliased key")
		}
		all := s.All()
		if len(all) != 2 || all[0].Endpoint != "a" || all[1].Endpoint != "b" || !all[1].X509 {
			t.Fatal("ordered listing mismatch")
		}
		all[0].PSKKey[0] = 9
		for _, ep := range []string{"b", "fresh"} {
			if err := s.Put(server.SecurityInfo{Endpoint: ep, PSKIdentity: "old"}); !errors.Is(err, server.ErrDuplicatePSKIdentity) {
				t.Fatal("duplicate identity not rejected")
			}
		}
		if err := s.Put(server.SecurityInfo{Endpoint: "a", PublicKey: []byte{4}}); !errors.Is(err, server.ErrRPKUnsupported) {
			t.Fatal("RPK not rejected")
		}
		got, ok = s.ByEndpoint("b")
		if !ok || !got.X509 {
			t.Fatal("failed update changed record")
		}
		a.PSKIdentity = "new"
		if err := s.Put(a); err != nil {
			t.Fatal(err)
		}
		a.PSKKey[0] = 9
		got, ok = s.ByEndpoint("a")
		if !ok || got.UpdatedAt.Before(first) || got.UpdatedAt.Equal(a.UpdatedAt) || got.PSKKey[0] != 1 {
			t.Fatal("replacement mismatch")
		}
		if _, ok := s.ByPSKIdentity("old"); ok {
			t.Fatal("old identity still indexed")
		}
		if err := s.Put(server.SecurityInfo{Endpoint: "c", PSKIdentity: "old"}); err != nil {
			t.Fatal("old identity not freed")
		}
		got, ok, err = s.Remove("a")
		if err != nil || !ok || got.PSKIdentity != "new" || got.PSKKey[0] != 1 {
			t.Fatal("remove mismatch")
		}
		if _, ok := s.ByPSKIdentity("new"); ok {
			t.Fatal("removed identity still indexed")
		}
		if _, ok, err := s.Remove("a"); err != nil || ok {
			t.Fatal("removed endpoint still present")
		}
		if _, ok := s.ByEndpoint("missing"); ok {
			t.Fatal("missing endpoint found")
		}
		if _, ok := s.ByPSKIdentity(""); ok {
			t.Fatal("empty identity found")
		}
	})
}

func TestSecurityStoreReopen(t *testing.T) {
	dsn := testDSN(t)
	db, err := postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	value := server.SecurityInfo{Endpoint: "persisted", PSKIdentity: "identity", PSKKey: []byte{3, 2, 1}}
	if err := db.Security().Put(value); err != nil {
		t.Fatal(err)
	}
	if err := db.Security().Put(server.SecurityInfo{Endpoint: "certificate", X509: true}); err != nil {
		t.Fatal(err)
	}
	before, ok := db.Security().ByEndpoint(value.Endpoint)
	if !ok || before.UpdatedAt.IsZero() {
		t.Fatal("missing timestamp")
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	got, ok := db.Security().ByPSKIdentity(value.PSKIdentity)
	if !ok || got.Endpoint != value.Endpoint || !bytes.Equal(got.PSKKey, value.PSKKey) || !got.UpdatedAt.Equal(before.UpdatedAt) {
		t.Fatal("credential did not survive reopen")
	}
	got, ok = db.Security().ByEndpoint("certificate")
	if !ok || !got.X509 {
		t.Fatal("certificate did not survive reopen")
	}
}
