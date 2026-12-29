package postgres_test

import (
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store/postgres"
)

// A lost database must surface as an error, never as a panic (#959).
func TestRegistrationsReturnErrorsWhenDatabaseUnavailable(t *testing.T) {
	db, err := postgres.OpenDB(testDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	s := registrationStore(t, db)
	r := &server.Registration{ID: "one", Endpoint: "device", Lifetime: time.Hour}
	s.Add(r)
	security := db.Security()
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	calls := map[string]func(){
		"Add":        func() { s.Add(r) },
		"ByID":       func() { s.ByID("one") },
		"ByEndpoint": func() { s.ByEndpoint("device") },
		"Update":     func() { s.Update(r) },
		"Remove":     func() { s.Remove("one") },
		"All":        func() { s.All() },
		"PublishCommitted": func() {
			s.(server.CommittedRegistrationPublisher).PublishCommitted(&server.Registration{ID: "two", Endpoint: "device"})
		},
	}
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if p := recover(); p != nil {
					t.Fatalf("panicked: %v", p)
				}
			}()
			call()
		})
	}

	adder, ok := s.(server.CheckedAdder)
	if !ok {
		t.Fatal("store cannot report a failed Add")
	}
	checked, ok := s.(server.CheckedStore)
	if !ok {
		t.Fatal("store cannot report failures")
	}
	failures := map[string]func() error{
		"AddChecked":        func() error { _, err := adder.AddChecked(r); return err },
		"ByIDChecked":       func() error { _, _, err := checked.ByIDChecked("one"); return err },
		"ByEndpointChecked": func() error { _, _, err := checked.ByEndpointChecked("device"); return err },
		"UpdateChecked":     func() error { _, err := checked.UpdateChecked(r); return err },
		"RemoveChecked":     func() error { _, _, err := checked.RemoveChecked("one"); return err },
		"AllChecked":        func() error { _, err := checked.AllChecked(); return err },
		"Security.ByEndpointChecked": func() error {
			_, _, err := security.ByEndpointChecked("device")
			return err
		},
		"Security.ByPSKIdentityChecked": func() error {
			_, _, err := security.ByPSKIdentityChecked("identity")
			return err
		},
	}
	for name, call := range failures {
		t.Run(name, func(t *testing.T) {
			if err := call(); !errors.Is(err, server.ErrRegistrationUnavailable) {
				t.Fatalf("error = %v, want ErrRegistrationUnavailable", err)
			}
		})
	}
}

// A payload that does not decode is a storage failure too.
func TestRegistrationsReturnErrorOnCorruptPayload(t *testing.T) {
	dsn := testDSN(t)
	db, err := postgres.OpenDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := registrationStore(t, db)
	s.Add(&server.Registration{ID: "one", Endpoint: "device"})
	raw, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, err := raw.Exec(`UPDATE registrations SET payload='[]'`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := server.Checked(s).ByIDChecked("one"); !errors.Is(err, server.ErrRegistrationUnavailable) {
		t.Fatalf("error = %v, want ErrRegistrationUnavailable", err)
	}
}
