package postgres_test

import (
	"context"
	"database/sql"
	"testing"

	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store/postgres"
)

var _ server.CommittedRegistrationPublisher = (*postgres.Registrations)(nil)

func TestRegistrationsAddTx(t *testing.T) {
	dsn := testDSN(t)
	db, err := postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	raw, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	s := db.Registrations().(*postgres.Registrations)
	original := &server.Registration{ID: "original", Endpoint: "device"}
	s.Add(original)
	for _, commit := range []bool{false, true} {
		tx, err := raw.Begin()
		if err != nil {
			t.Fatal(err)
		}
		next := &server.Registration{ID: "next", Endpoint: "device"}
		old, err := s.AddTx(context.Background(), tx, next)
		if err != nil {
			t.Fatal(err)
		}
		if old == nil || old.ID != original.ID {
			t.Fatalf("replacement: %+v", old)
		}
		if commit {
			err = tx.Commit()
		} else {
			err = tx.Rollback()
		}
		if err != nil {
			t.Fatal(err)
		}
		got, ok := s.ByEndpoint("device")
		if !ok {
			t.Fatal("registration missing")
		}
		want := original.ID
		if commit {
			want = next.ID
		}
		if got.ID != want {
			t.Fatalf("got %s, want %s", got.ID, want)
		}
	}
}

func TestRegistrationsPublishCommitted(t *testing.T) {
	dsn := testDSN(t)
	db, err := postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	raw, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	s := db.Registrations().(*postgres.Registrations)
	r := &server.Registration{ID: "new", Endpoint: "device"}
	tx, err := raw.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddTx(context.Background(), tx, r); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	s.PublishCommitted(r)
	if got, ok := s.ByID(r.ID); !ok || got != r {
		t.Fatal("live peer not published")
	}
	s.Remove(r.ID)
	s.PublishCommitted(r)
	if _, ok := s.ByID(r.ID); ok {
		t.Fatal("removed registration published")
	}
}
