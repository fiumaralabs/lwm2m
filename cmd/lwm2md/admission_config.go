package main

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/fiumaralabs/lwm2m/admission"
	"github.com/fiumaralabs/lwm2m/store/postgres"
)

type admissionSettings struct {
	URL                           string
	Timeout                       time.Duration
	RequestKeyRef, ResponseKeyRef string
	PostgresMaxConns              int           // with -store=postgres
	PostgresCallTimeout           time.Duration // with -store=postgres; 0 keeps the default
}

// defaultAdmissionPostgresMaxConns leaves most of PostgreSQL's default of 100
// connections free. Registrations are serialized by a table lock, so a larger
// pool does not make them faster.
const defaultAdmissionPostgresMaxConns = 10

func uplinkClockFloor(h *admissionHook) (time.Time, error) {
	if h == nil {
		return time.Time{}, nil
	}
	return h.store().LatestUplinkReceiptTime(context.Background())
}

// admissionHook holds the optional Register admission components.
type admissionHook struct {
	client   *admission.Client
	bindings *admission.SQLiteBindingStore // with -store=sqlite
	postgres *postgresAdmission            // with -store=postgres
	admitted sync.Map
}

func (h *admissionHook) Close() error {
	if h == nil {
		return nil
	}
	return h.store().Close()
}

func buildAdmissionHook(cfg admissionSettings, store string) (*admissionHook, error) {
	if cfg.URL == "" {
		if cfg.RequestKeyRef != "" || cfg.ResponseKeyRef != "" {
			return nil, fmt.Errorf("admission-url is required when key references are configured")
		}
		return nil, nil
	}
	driver, source, _ := strings.Cut(store, ":")
	if (driver != "sqlite" && driver != "postgres") || source == "" {
		return nil, fmt.Errorf("admission requires -store=sqlite:<path> or -store=postgres:<dsn>")
	}
	if cfg.Timeout <= 0 || cfg.Timeout > 30*time.Second {
		return nil, fmt.Errorf("admission-timeout must be positive and at most 30s")
	}
	if strings.TrimSpace(cfg.RequestKeyRef) == "" || strings.TrimSpace(cfg.ResponseKeyRef) == "" || cfg.RequestKeyRef == cfg.ResponseKeyRef {
		return nil, fmt.Errorf("admission request and response key-ref must be distinct and nonempty")
	}
	u, err := url.Parse(cfg.URL)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.Path != "/v1/admission-decisions" || u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("invalid admission-url: expected https URL with path /v1/admission-decisions")
	}
	if driver == "postgres" && cfg.PostgresMaxConns < 1 {
		return nil, fmt.Errorf("admission-postgres-max-conns must be at least 1")
	}
	hook := &admissionHook{}
	if driver == "postgres" {
		db, err := postgres.OpenDB(source)
		if err != nil {
			// The cause can contain the DSN.
			return nil, fmt.Errorf("cannot open PostgreSQL admission store")
		}
		db.SetMaxConns(cfg.PostgresMaxConns)
		if cfg.PostgresCallTimeout > 0 {
			db.SetCallTimeout(cfg.PostgresCallTimeout)
		}
		hook.postgres = &postgresAdmission{postgres.NewAdmissionStore(db), db}
	} else if hook.bindings, err = admission.OpenSQLiteBindingStore(source); err != nil {
		return nil, fmt.Errorf("admission binding store: %w", err)
	}
	ids, err := hook.store().AdmittedIdentities(context.Background(), "default")
	if err != nil {
		hook.Close()
		return nil, fmt.Errorf("load admitted identities: %w", err)
	}
	hook.client = admission.NewClient(admission.Config{Enabled: true, Endpoint: cfg.URL, Timeout: cfg.Timeout, RequestSecretRefs: []string{cfg.RequestKeyRef}, ResponseSecretRefs: []string{cfg.ResponseKeyRef}, BindingStore: hook.store()})
	for _, id := range ids {
		hook.admitted.Store(id, struct{}{})
	}
	return hook, nil
}
