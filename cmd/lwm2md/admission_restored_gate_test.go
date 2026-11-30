package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/admission"
	"github.com/fiumaralabs/lwm2m/apiv1"
	"github.com/fiumaralabs/lwm2m/leshanapi"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/fiumaralabs/lwm2m/transport/coap"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

func TestAdmissionRestoredRegistrationRemainsAvailable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "daemon.db")
	devices, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	devices.Registrations().Add(&server.Registration{ID: "old", Endpoint: "restored", Version: "1.1", Lifetime: time.Hour, LastUpdate: now, RegisteredAt: now, Identity: server.Identity{Mode: server.ModePSK, PSKIdentity: "restored-id"}})
	devices.Close()
	var calls atomic.Int32
	policy := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1); w.WriteHeader(500) }))
	defer policy.Close()
	for restart := 0; restart < 2; restart++ {
		func() {
			var devices *sqlite.Devices
			var err error
			deadline := time.Now().Add(3 * time.Second)
			for {
				devices, err = sqlite.Open(path)
				if err == nil || time.Now().After(deadline) {
					break
				}
				time.Sleep(20 * time.Millisecond)
			}
			if err != nil {
				t.Fatalf("restart %d open: %v", restart, err)
			}
			defer devices.Close()
			hook, err := buildAdmissionHook(admissionSettings{URL: policy.URL + "/v1/admission-decisions", Timeout: time.Second, RequestKeyRef: "UNSET_REQUEST_KEY", ResponseKeyRef: "UNSET_RESPONSE_KEY"}, "sqlite:"+path)
			if err != nil {
				t.Fatal(err)
			}
			defer hook.Close()
			hook.client = admission.NewClient(admission.Config{Enabled: true, Endpoint: policy.URL + "/v1/admission-decisions", Timeout: time.Second, RequestSecrets: []string{"whsec_cmVxdWVzdC1rZXk="}, ResponseSecrets: []string{"whsec_cmVzcG9uc2Uta2V5"}, Transport: policy.Client().Transport, BindingStore: hook.bindings})
			srv, _, executor, dispatcher := newDaemonWithAdmission(server.Config{}, leshanapi.New(leshanapi.Options{Prefix: "/api"}), apiv1.Keys{}, true, apiv1.NewMemoryBootstrapSessionStore(), nil, hook, devices)
			defer srv.Close()
			defer executor.Close()
			defer dispatcher.Close()
			key := []byte("0123456789abcdef")
			if err := srv.Security().Put(server.SecurityInfo{Endpoint: "restored", PSKIdentity: "restored-id", PSKKey: key}); err != nil {
				t.Fatal(err)
			}
			cb := coap.New(srv)
			defer cb.Close()
			addr, err := cb.ListenDTLS("127.0.0.1:0", coap.DTLSConfig{})
			if err != nil {
				t.Fatal(err)
			}
			c := testclient.New(testclient.Config{Endpoint: "restored"})
			defer c.Close()
			if err := c.DialDTLS(addr.String(), testclient.PSKConfig("restored-id", key)...); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if restart == 0 {
				res, err := c.Raw(ctx, codes.POST, "/rd/old", []string{"lt=601"}, nil, nil)
				if err != nil || res.Code != codes.Changed {
					t.Fatalf("restored Update: %+v, %v", res, err)
				}
			}
			res, err := c.Register(ctx)
			if err != nil || res.Code != codes.Created {
				t.Fatalf("restart %d re-register: %+v, %v; want Created", restart, res, err)
			}
		}()
		bindings, err := admission.OpenSQLiteBindingStore(path)
		if err != nil {
			t.Fatal(err)
		}
		id, err := admissionIdentity("restored", server.Identity{Mode: server.ModePSK, PSKIdentity: "restored-id"})
		if err != nil {
			t.Fatal(err)
		}
		ok, err := bindings.IsAdmitted(context.Background(), "default", id, "")
		bindings.Close()
		if err != nil || !ok {
			t.Fatalf("restart %d durable admission: %v, %v", restart, ok, err)
		}
	}
	if calls.Load() != 0 {
		t.Fatalf("policy calls = %d, want 0", calls.Load())
	}
}

func TestAdmissionDisabledRegisterUpdate(t *testing.T) {
	var calls atomic.Int32
	policy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1) }))
	defer policy.Close()
	hook, err := buildAdmissionHook(admissionSettings{}, "memory")
	if err != nil || hook != nil {
		t.Fatalf("disabled hook = %v, %v", hook, err)
	}
	srv, _, executor, dispatcher := newDaemonWithAdmission(server.Config{}, leshanapi.New(leshanapi.Options{Prefix: "/api"}), apiv1.Keys{}, true, apiv1.NewMemoryBootstrapSessionStore(), nil, hook, nil)
	defer srv.Close()
	defer executor.Close()
	defer dispatcher.Close()
	cb := coap.New(srv)
	defer cb.Close()
	addr, err := cb.ListenUDP("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	c := testclient.New(testclient.Config{Endpoint: "disabled"})
	defer c.Close()
	if err := c.Dial(addr.String()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	res, err := c.Register(ctx)
	if err != nil || res.Code != codes.Created {
		t.Fatalf("Register = %+v, %v", res, err)
	}
	res, err = c.Update(ctx, []string{"lt=601"}, nil)
	if err != nil || res.Code != codes.Changed {
		t.Fatalf("Update = %+v, %v", res, err)
	}
	if calls.Load() != 0 {
		t.Fatalf("disabled hook made %d calls", calls.Load())
	}
}
