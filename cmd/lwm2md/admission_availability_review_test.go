package main

import (
	"context"
	"database/sql"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/admission"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

type restoredPeer struct{ id server.Identity }

func (p restoredPeer) Identity() server.Identity { return p.id }
func (p restoredPeer) RemoteAddr() net.Addr      { return nil }
func (p restoredPeer) Binding() string           { return "U" }
func (p restoredPeer) Exchange(context.Context, *server.Message) (*server.Message, error) {
	return nil, nil
}

func TestRestoredNoSecIngress(t *testing.T) {
	var calls atomic.Int32
	policy := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1); w.WriteHeader(500) }))
	defer policy.Close()
	path := filepath.Join(t.TempDir(), "state.db")
	db, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	id := server.Identity{Mode: server.ModeNoSec, Addr: "127.0.0.1:1234"}
	db.Registrations().Add(&server.Registration{ID: "old", Endpoint: "device", Identity: id, Version: "1.1", Lifetime: time.Hour, LastUpdate: time.Now()})
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	h, err := buildAdmissionHook(admissionSettings{URL: "https://example.com/v1/admission-decisions", Timeout: time.Second, RequestKeyRef: "A", ResponseKeyRef: "B"}, "sqlite:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	h.client = admission.NewClient(admission.Config{Enabled: true, Endpoint: policy.URL + "/v1/admission-decisions", Timeout: time.Second, RequestSecrets: []string{"whsec_cmVxdWVzdC1rZXk="}, ResponseSecrets: []string{"whsec_cmVzcG9uc2Uta2V5"}, Transport: policy.Client().Transport, BindingStore: h.bindings})
	s := newAdmittingRegistrations(db.Registrations(), h)
	if !s.AdmittedIngress("device", id) {
		t.Fatal("restored NoSec ingress denied")
	}
	if s.AdmittedIngress("other", id) || s.AdmittedIngress("device", server.Identity{Addr: "127.0.0.1:1235"}) {
		t.Fatal("unrestored NoSec ingress admitted")
	}
	srv := server.New(server.Config{Store: s})
	defer srv.Close()
	resp, after := srv.HandleUplink(&restoredPeer{id}, &server.Message{Code: codes.POST, Path: "/rd/old", Query: []string{"lt=601"}})
	after()
	if resp == nil || resp.Code != codes.Changed {
		t.Fatalf("restored Update = %+v", resp)
	}
	if _, ok := s.Remove("old"); !ok {
		t.Fatal("remove restored registration")
	}
	for _, peer := range []struct {
		endpoint string
		identity server.Identity
	}{
		{"other", id}, {"device", server.Identity{Mode: server.ModeNoSec, Addr: "127.0.0.1:1235"}},
	} {
		_, err := s.AddCheckedContext(server.RegisterContext{Endpoint: peer.endpoint, Identity: peer.identity}, &server.Registration{ID: "intruder", Endpoint: peer.endpoint, Identity: peer.identity})
		if err == nil {
			t.Fatal("unrestored NoSec Register admitted")
		}
	}
	resp, after = srv.HandleUplink(&restoredPeer{id}, &server.Message{Code: codes.POST, Path: "/rd", Query: []string{"ep=device", "lt=600", "lwm2m=1.1"}})
	if after != nil {
		after()
	}
	if resp == nil || resp.Code != codes.Created {
		t.Fatalf("restored Register after removal = %+v", resp)
	}
	resp, after = srv.HandleUplink(&restoredPeer{id}, &server.Message{Code: codes.POST, Path: "/rd", Query: []string{"ep=device", "lt=600", "lwm2m=1.1"}})
	if after != nil {
		after()
	}
	if resp == nil || resp.Code != codes.Created {
		t.Fatalf("restored Register with existing registration = %+v", resp)
	}
	if !s.AdmittedIngress("device", id) {
		t.Fatal("re-registered NoSec ingress denied")
	}
	if calls.Load() != 0 {
		t.Fatalf("policy calls = %d, want 0", calls.Load())
	}
}

func TestRestoredPSKRegisterAfterGrandfatherWriteFailure(t *testing.T) {
	var calls atomic.Int32
	policy := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1); w.WriteHeader(500) }))
	defer policy.Close()
	path := filepath.Join(t.TempDir(), "state.db")
	db, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	id := server.Identity{Mode: server.ModePSK, PSKIdentity: "old-key"}
	db.Registrations().Add(&server.Registration{ID: "old", Endpoint: "device", Identity: id})
	second := server.Identity{Mode: server.ModePSK, PSKIdentity: "second-key"}
	db.Registrations().Add(&server.Registration{ID: "second-old", Endpoint: "second", Identity: second})
	third := server.Identity{Mode: server.ModePSK, PSKIdentity: "third-key"}
	db.Registrations().Add(&server.Registration{ID: "third-old", Endpoint: "third", Identity: third})
	h, err := buildAdmissionHook(admissionSettings{URL: "https://example.com/v1/admission-decisions", Timeout: time.Second, RequestKeyRef: "A", ResponseKeyRef: "B"}, "sqlite:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	h.client = admission.NewClient(admission.Config{Enabled: true, Endpoint: policy.URL + "/v1/admission-decisions", Timeout: time.Second, RequestSecrets: []string{"whsec_cmVxdWVzdC1rZXk="}, ResponseSecrets: []string{"whsec_cmVzcG9uc2Uta2V5"}, Transport: policy.Client().Transport, BindingStore: h.bindings})
	raw, err := sql.Open("sqlite", sqliteTestDSN(path))
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	replacement := server.Identity{Mode: server.ModePSK, PSKIdentity: "replacement-key"}
	replacementID, err := admissionIdentity("device", replacement)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.bindings.GrandfatherIdentities(context.Background(), "default", []string{replacementID}); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`CREATE TRIGGER reject_grandfather BEFORE INSERT ON admission_stable_identities BEGIN SELECT RAISE(ABORT, 'injected'); END`); err != nil {
		t.Fatal(err)
	}
	s := newAdmittingRegistrations(db.Registrations(), h)
	if _, err := s.AddCheckedContext(server.RegisterContext{Endpoint: "device", Identity: replacement}, &server.Registration{ID: "replacement", Endpoint: "device", Identity: replacement}); err == nil {
		t.Fatal("replacement discarded the only durable restored identity")
	}
	if _, ok := db.Registrations().ByID("old"); !ok {
		t.Fatal("failed replacement changed restored registration")
	}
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
	if calls.Load() != 0 {
		t.Fatalf("policy calls = %d, want 0", calls.Load())
	}
	if _, ok := s.Remove("new"); ok {
		t.Fatal("removed the only durable source while grandfather writes are failing")
	}
	if _, ok := s.Remove("third-old"); ok {
		t.Fatal("removed third restored registration while writes are failing")
	}
	if _, err := raw.Exec(`DROP TRIGGER reject_grandfather`); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Remove("third-old"); !ok {
		t.Fatal("remove restored registration after writes recover")
	}
	if _, err := s.AddCheckedContext(server.RegisterContext{Endpoint: "second", Identity: second}, &server.Registration{ID: "second-new", Endpoint: "second", Identity: second}); err != nil {
		t.Fatalf("re-register after writes recover: %v", err)
	}
	secondID, err := admissionIdentity("second", second)
	if err != nil {
		t.Fatal(err)
	}
	if admitted, err := h.bindings.IsAdmitted(context.Background(), "default", secondID, ""); err != nil || !admitted {
		t.Fatalf("recovered fallback did not persist identity: admitted=%v err=%v", admitted, err)
	}
	if _, err := s.AddCheckedContext(server.RegisterContext{Endpoint: "device", Identity: replacement}, &server.Registration{ID: "replacement", Endpoint: "device", Identity: replacement}); err != nil {
		t.Fatalf("replacement after writes recover: %v", err)
	}
	if _, ok := s.Remove("replacement"); !ok {
		t.Fatal("remove replacement after writes recover")
	}
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	h, err = buildAdmissionHook(admissionSettings{URL: "https://example.com/v1/admission-decisions", Timeout: time.Second, RequestKeyRef: "A", ResponseKeyRef: "B"}, "sqlite:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	h.client = admission.NewClient(admission.Config{Enabled: true, Endpoint: policy.URL + "/v1/admission-decisions", Timeout: time.Second, RequestSecrets: []string{"whsec_cmVxdWVzdC1rZXk="}, ResponseSecrets: []string{"whsec_cmVzcG9uc2Uta2V5"}, Transport: policy.Client().Transport, BindingStore: h.bindings})
	s = newAdmittingRegistrations(db.Registrations(), h)
	other := server.Identity{Mode: server.ModePSK, PSKIdentity: "other-key"}
	if _, err := s.AddCheckedContext(server.RegisterContext{Endpoint: "device", Identity: other}, &server.Registration{ID: "intruder", Endpoint: "device", Identity: other}); err == nil {
		t.Fatal("different credential admitted after removal")
	}
	calls.Store(0)
	_, err = s.AddCheckedContext(server.RegisterContext{Endpoint: "device", Identity: id}, &server.Registration{ID: "again", Endpoint: "device", Identity: id})
	if err != nil {
		t.Fatalf("restored Register after removal: %v", err)
	}
	if calls.Load() != 0 {
		t.Fatalf("policy calls after removal = %d, want 0", calls.Load())
	}
	if _, err := s.AddCheckedContext(server.RegisterContext{Endpoint: "third", Identity: third}, &server.Registration{ID: "third-again", Endpoint: "third", Identity: third}); err != nil {
		t.Fatalf("restored Register after removal and restart: %v", err)
	}
	if calls.Load() != 0 {
		t.Fatalf("policy calls after third restart = %d, want 0", calls.Load())
	}
	if _, err := s.AddCheckedContext(server.RegisterContext{Endpoint: "device", Identity: other}, &server.Registration{ID: "intruder", Endpoint: "device", Identity: other}); err == nil {
		t.Fatal("unadmitted identity replaced restored registration")
	}
}
