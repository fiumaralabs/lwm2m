package main

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
)

func TestRestoredNoSecIngress(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	db, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	id := server.Identity{Mode: server.ModeNoSec, Addr: "127.0.0.1:1234"}
	db.Registrations().Add(&server.Registration{ID: "old", Endpoint: "device", Identity: id})
	h, err := buildAdmissionHook(admissionSettings{URL: "https://example.com/v1/admission-decisions", Timeout: time.Second, RequestKeyRef: "A", ResponseKeyRef: "B"}, "sqlite:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	s := newAdmittingRegistrations(db.Registrations(), h)
	if !s.AdmittedIngress("device", id) {
		t.Fatal("restored NoSec ingress denied")
	}
	if s.AdmittedIngress("other", id) || s.AdmittedIngress("device", server.Identity{Addr: "127.0.0.1:1235"}) {
		t.Fatal("unrestored NoSec ingress admitted")
	}
}

func TestRestoredPSKRegisterAfterGrandfatherWriteFailure(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	db, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	id := server.Identity{Mode: server.ModePSK, PSKIdentity: "old-key"}
	db.Registrations().Add(&server.Registration{ID: "old", Endpoint: "device", Identity: id})
	h, err := buildAdmissionHook(admissionSettings{URL: "https://example.com/v1/admission-decisions", Timeout: time.Second, RequestKeyRef: "A", ResponseKeyRef: "B"}, "sqlite:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, err := raw.Exec(`CREATE TRIGGER reject_grandfather BEFORE INSERT ON admission_stable_identities BEGIN SELECT RAISE(ABORT, 'injected'); END`); err != nil {
		t.Fatal(err)
	}
	s := newAdmittingRegistrations(db.Registrations(), h)
	if !s.AdmittedIngress("device", id) {
		t.Fatal("restored identity not cached")
	}
	_, err = s.AddCheckedContext(server.RegisterContext{Endpoint: "device", Identity: id}, &server.Registration{ID: "new", Endpoint: "device", Identity: id})
	if err != nil {
		t.Fatalf("restored Register after write failure: %v", err)
	}
	if _, ok := db.Registrations().ByID("new"); !ok {
		t.Fatal("re-registration not stored")
	}
}
