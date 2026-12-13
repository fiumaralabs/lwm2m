package main

import (
	"bytes"
	"context"
	"database/sql"
	"log"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/apiv1"
	"github.com/fiumaralabs/lwm2m/leshanapi"
	"github.com/fiumaralabs/lwm2m/link"
	"github.com/fiumaralabs/lwm2m/model"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

func TestSendPersistenceFailureWithoutAdmission(t *testing.T) {
	for _, tc := range []struct{ table, diagnostic string }{
		{"timeseries_points", "time series append"},
		{"state_values", "record send values"},
		{"events", "append send event"},
	} {
		t.Run(tc.table, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "db")
			devices, err := sqlite.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer devices.Close()
			id := server.Identity{Mode: server.ModePSK, PSKIdentity: "test-id"}
			devices.Registrations().Add(&server.Registration{ID: "r", Endpoint: "e", Identity: id, LastUpdate: time.Now(), Lifetime: time.Hour, Objects: []link.Object{{ID: 3}}})
			db, err := sql.Open("sqlite", sqliteTestDSN(path))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if _, err := db.Exec(`CREATE TRIGGER fail_send BEFORE INSERT ON ` + tc.table + ` BEGIN SELECT RAISE(FAIL, 'injected'); END`); err != nil {
				t.Fatal(err)
			}
			models := server.NewModels(model.Default())
			srv, _, executor, dispatcher := newDaemonWithAdmission(server.Config{Schema: models.Schema, Store: devices.Registrations()}, leshanapi.New(leshanapi.Options{}), apiv1.Keys{}, true, apiv1.NewMemoryBootstrapSessionStore(), nil, nil, devices)
			defer srv.Close()
			defer executor.Close()
			defer dispatcher.Close()
			var logs bytes.Buffer
			old := log.Writer()
			log.SetOutput(&logs)
			defer log.SetOutput(old)
			cf := lwm2m.FormatSenMLJSON
			mid := uint16(42)
			msg := &server.Message{Code: codes.POST, Path: "/dp", Format: &cf, MessageID: &mid, Payload: []byte(`[{"n":"/3/0/9","v":42}]`)}
			resp, after := srv.HandleUplink(receiptPeer{id: id}, msg)
			after()
			if resp.Code != codes.Changed {
				t.Fatalf("response %v", resp.Code)
			}
			if !strings.Contains(logs.String(), tc.diagnostic) || !strings.Contains(logs.String(), "injected") {
				t.Fatalf("missing diagnostic %q: %s", tc.diagnostic, logs.String())
			}
			for _, table := range []string{"timeseries_points", "state_values", "events"} {
				if table == tc.table {
					continue
				}
				query := `SELECT count(*) FROM ` + table
				if table == "events" {
					query += ` WHERE type='lwm2m.send'`
				}
				var count int
				if err := db.QueryRow(query).Scan(&count); err != nil || count != 1 {
					t.Errorf("%s count=%d err=%v", table, count, err)
				}
			}
		})
	}
}

func TestSendEventStoreFailureRetry(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	devices, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer devices.Close()
	id := server.Identity{Mode: server.ModePSK, PSKIdentity: "test-id"}
	devices.Registrations().Add(&server.Registration{ID: "r", Endpoint: "e", Identity: id, LastUpdate: time.Now(), Lifetime: time.Hour, Objects: []link.Object{{ID: 3}}})
	hook, err := buildAdmissionHook(admissionSettings{URL: "https://example.com/v1/admission-decisions", Timeout: time.Second, RequestKeyRef: "UNSET_REQUEST_KEY", ResponseKeyRef: "UNSET_RESPONSE_KEY"}, "sqlite:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer hook.Close()
	if _, err := hook.bindings.OpenRun(context.Background()); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", sqliteTestDSN(path))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TRIGGER fail_send BEFORE INSERT ON events WHEN NEW.type = 'lwm2m.send' BEGIN SELECT RAISE(FAIL, 'injected'); END`); err != nil {
		t.Fatal(err)
	}
	srv, _, executor, dispatcher := newDaemonWithAdmission(server.Config{}, leshanapi.New(leshanapi.Options{}), apiv1.Keys{}, false, apiv1.NewMemoryBootstrapSessionStore(), nil, hook, devices)
	defer srv.Close()
	defer executor.Close()
	defer dispatcher.Close()
	var outcomes []string
	srv.SetUplinkCompletionHookForTest(func(c server.UplinkCompletion) { outcomes = append(outcomes, c.Outcome) })
	defer srv.SetUplinkCompletionHookForTest(nil)
	cf := lwm2m.FormatSenMLJSON
	mid := uint16(42)
	msg := &server.Message{Code: codes.POST, Path: "/dp", Format: &cf, MessageID: &mid, Payload: []byte(`[{"n":"/3/0/0","vs":"value"}]`)}
	send := func() {
		t.Helper()
		resp, after := srv.HandleUplink(receiptPeer{id: id}, msg)
		after()
		if resp.Code != codes.Changed {
			t.Fatalf("response %v", resp.Code)
		}
	}
	send()
	if len(outcomes) != 1 || outcomes[0] != "error" {
		t.Fatalf("failed send outcomes %v", outcomes)
	}
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM events WHERE type='lwm2m.send'`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("failed events=%d err=%v", count, err)
	}
	if _, err := db.Exec(`DROP TRIGGER fail_send`); err != nil {
		t.Fatal(err)
	}
	send()
	send()
	if len(outcomes) != 3 || outcomes[1] != "recorded" || outcomes[2] != "duplicate" {
		t.Fatalf("retry outcomes %v", outcomes)
	}
	if err := db.QueryRow(`SELECT count(*) FROM events WHERE type='lwm2m.send'`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("events=%d err=%v", count, err)
	}
}
