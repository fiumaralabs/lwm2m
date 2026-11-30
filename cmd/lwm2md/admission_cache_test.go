package main

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/admission"
	"github.com/fiumaralabs/lwm2m/server"
)

func TestAdmissionCacheRestoredAndAvailableAfterStoreFailure(t *testing.T) {
	path := filepath.Join(t.TempDir(), "daemon.db")
	settings := admissionSettings{URL: "https://example.com/v1/admission-decisions", Timeout: time.Second, RequestKeyRef: "UNSET_REQUEST_KEY", ResponseKeyRef: "UNSET_RESPONSE_KEY"}
	h, err := buildAdmissionHook(settings, "sqlite:"+path)
	if err != nil {
		t.Fatal(err)
	}
	id := server.Identity{Mode: server.ModePSK, PSKIdentity: "credential"}
	key, err := admissionIdentity("endpoint", id)
	if err != nil {
		t.Fatal(err)
	}
	b := admission.Binding{ExchangeID: "one", TenantID: "default", IdentityID: key, Fingerprint: "fp", DecisionDigest: "digest"}
	r := admission.Receipt{DecisionID: "decision", DecisionDigest: "digest", ExpiresAt: time.Now().Add(time.Hour)}
	if err := h.bindings.CommitAdmitted(context.Background(), b, r, func(*sql.Tx) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	h, err = buildAdmissionHook(settings, "sqlite:"+path)
	if err != nil {
		t.Fatal(err)
	}
	store := &admittingRegistrations{hook: h}
	if !store.AdmittedIngress("endpoint", id) {
		t.Fatal("durable admission not loaded at restart")
	}
	if store.AdmittedIngress("other", id) || store.AdmittedIngress("endpoint", server.Identity{Mode: server.ModePSK, PSKIdentity: "other"}) {
		t.Fatal("unadmitted identity accepted")
	}
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	if !store.AdmittedIngress("endpoint", id) {
		t.Fatal("store failure rejected admitted identity")
	}
}
