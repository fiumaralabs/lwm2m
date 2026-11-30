package main

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/apiv1"
	"github.com/fiumaralabs/lwm2m/leshanapi"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/fiumaralabs/lwm2m/transport/coap"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

func TestAdmissionRestoredUnadmittedUpdateRequiresDecision(t *testing.T) {
	path := filepath.Join(t.TempDir(), "daemon.db")
	devices, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer devices.Close()
	now := time.Now()
	devices.Registrations().Add(&server.Registration{ID: "old", Endpoint: "restored", Version: "1.1", Lifetime: time.Hour, LastUpdate: now, RegisteredAt: now, Identity: server.Identity{Mode: server.ModePSK, PSKIdentity: "restored-id"}})
	hook, err := buildAdmissionHook(admissionSettings{URL: "https://example.com/v1/admission-decisions", Timeout: time.Second, RequestKeyRef: "UNSET_REQUEST_KEY", ResponseKeyRef: "UNSET_RESPONSE_KEY"}, "sqlite:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer hook.Close()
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
	res, err := c.Raw(ctx, codes.POST, "/rd/old", []string{"lt=601"}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Code != codes.Forbidden {
		t.Fatalf("unadmitted restored identity Update: %v, want Forbidden", res.Code)
	}
	reg, ok := devices.Registrations().ByID("old")
	if !ok || !reg.LastUpdate.Equal(now) || reg.Lifetime != time.Hour {
		t.Fatalf("rejected Update changed registration: %+v", reg)
	}
	res, err = c.Raw(ctx, codes.POST, "/dp", nil, nil, nil)
	if err != nil || res.Code != codes.Forbidden {
		t.Fatalf("unadmitted Send = %+v, %v; want Forbidden", res, err)
	}
}
