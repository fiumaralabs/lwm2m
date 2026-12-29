package main

import (
	"context"
	"database/sql"
	"testing"

	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store/postgres"
)

// A restored identity whose startup write failed must become durable in the
// transaction that replaces its last registration.
func TestAdmissionPostgresReplacementKeepsRestoredIdentity(t *testing.T) {
	db, err := postgres.OpenDB(admissionPostgresDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	hook := &admissionHook{postgres: &postgresAdmission{postgres.NewAdmissionStore(db), db}}
	defer hook.Close()
	ctx := context.Background()
	restored := server.Identity{Mode: server.ModePSK, PSKIdentity: "restored"}
	id, err := admissionIdentity("device", restored)
	if err != nil {
		t.Fatal(err)
	}
	registrations := db.Registrations().(Registrations)
	s := &admittingRegistrations{Registrations: registrations, hook: hook, restoredFallback: map[string]struct{}{id: {}}}
	// The second round finds the identity already stored.
	for _, round := range []string{"first", "second"} {
		registrations.Add(&server.Registration{ID: round + "-old", Endpoint: "device", Identity: restored})
		err := hook.store().CommitRestored(ctx, func(tx *sql.Tx) error {
			_, err := s.addTx(ctx, tx, &server.Registration{ID: round, Endpoint: "device", Identity: server.Identity{Mode: server.ModePSK, PSKIdentity: "new"}})
			return err
		})
		if err != nil {
			t.Fatalf("%s replacement: %v", round, err)
		}
		if admitted, err := hook.store().IsAdmitted(ctx, "default", id, ""); err != nil || !admitted {
			t.Fatalf("%s replacement lost the restored identity: admitted=%t err=%v", round, admitted, err)
		}
	}
}
