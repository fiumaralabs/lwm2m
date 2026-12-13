package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/admission"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
)

func TestNotifyMIDCommitAndCleanupFailureRecovery(t *testing.T) {
	for _, tc := range []struct {
		name, trigger string
		wantReceipt   int
	}{
		{"commit", `CREATE TRIGGER reject_completed BEFORE INSERT ON admission_uplink_receipts WHEN NEW.kind='effect_completed' BEGIN SELECT RAISE(FAIL, 'injected completed failure'); END`, 0},
		{"cleanup", `CREATE TRIGGER reject_cleanup BEFORE DELETE ON notify_pending_receipts BEGIN SELECT RAISE(FAIL, 'injected cleanup failure'); END`, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			path := filepath.Join(t.TempDir(), "db")
			devices, err := sqlite.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			hook, err := buildAdmissionHook(admissionSettings{URL: "https://example.com/v1/admission-decisions", Timeout: time.Second, RequestKeyRef: "request", ResponseKeyRef: "response"}, "sqlite:"+path)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = hook.bindings.OpenRun(ctx); err != nil {
				t.Fatal(err)
			}
			id := server.Identity{Mode: server.ModePSK, PSKIdentity: "test-id"}
			identity, err := admissionIdentity("e", id)
			if err != nil {
				t.Fatal(err)
			}
			if err = hook.bindings.GrandfatherIdentities(ctx, "default", []string{identity}); err != nil {
				t.Fatal(err)
			}
			db, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			// PendingUplink itself prunes expired records, so install the cleanup
			// trigger only after the effect has begun.
			if tc.name == "commit" {
				if _, err = db.Exec(tc.trigger); err != nil {
					t.Fatal(err)
				}
			}
			st := newAdmittingRegistrations(devices.Registrations(), hook)
			mid := uint16(42)
			at := time.Now().UTC().Truncate(time.Second)
			ran := false
			_, processErr, outcome := st.ProcessUplinkKeyed(&server.Registration{Endpoint: "e", Identity: id}, receiptPeer{id: id}, &server.Message{MessageID: &mid}, "notify", at, func(key string) error {
				ran = true
				if key == "" {
					t.Fatal("missing idempotency key")
				}
				if _, _, e := devices.Events().AppendKeyed("default", "lwm2m.notification", "e", key, json.RawMessage(`{}`)); e != nil {
					t.Fatal(e)
				}
				if tc.name == "cleanup" {
					if _, e := db.Exec(tc.trigger); e != nil {
						t.Fatal(e)
					}
				}
				return nil
			})
			if !ran || processErr == nil || outcome != "error" {
				t.Fatalf("ran=%v err=%v outcome=%q", ran, processErr, outcome)
			}
			if err = hook.Close(); err != nil {
				t.Fatal(err)
			}
			if err = devices.Close(); err != nil {
				t.Fatal(err)
			}
			if err = db.Close(); err != nil {
				t.Fatal(err)
			}
			reopened, err := admission.OpenSQLiteBindingStore(path)
			if err != nil {
				t.Fatal(err)
			}
			defer reopened.Close()
			if _, err = reopened.OpenRun(ctx); err != nil {
				t.Fatal(err)
			}
			gaps, err := reopened.ReceiptGaps(ctx, "default", at, at)
			if err != nil || len(gaps) == 0 {
				t.Fatalf("gaps=%v err=%v", gaps, err)
			}
			assertRecoveredCoverageIncomplete(t, reopened, at)
			db, err = sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			var events, receipts, pending int
			for _, q := range []struct {
				query string
				dest  *int
			}{
				{`SELECT count(*) FROM events WHERE type='lwm2m.notification'`, &events},
				{`SELECT count(*) FROM admission_uplink_receipts WHERE kind='effect_completed'`, &receipts},
				{`SELECT count(*) FROM notify_pending_receipts`, &pending},
			} {
				if err := db.QueryRow(q.query).Scan(q.dest); err != nil {
					t.Fatal(err)
				}
			}
			if events != 1 || receipts != tc.wantReceipt || pending != 1 {
				t.Fatalf("events=%d completed=%d pending=%d", events, receipts, pending)
			}
		})
	}
}

func TestNotifyMIDEffectFailureRecovery(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "db")
	devices, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	hook, err := buildAdmissionHook(admissionSettings{URL: "https://example.com/v1/admission-decisions", Timeout: time.Second, RequestKeyRef: "request", ResponseKeyRef: "response"}, "sqlite:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = hook.bindings.OpenRun(ctx); err != nil {
		t.Fatal(err)
	}
	id := server.Identity{Mode: server.ModePSK, PSKIdentity: "test-id"}
	st := newAdmittingRegistrations(devices.Registrations(), hook)
	mid := uint16(42)
	at := time.Now().UTC().Truncate(time.Second)
	ran := false
	_, processErr, outcome := st.ProcessUplinkKeyed(&server.Registration{Endpoint: "e", Identity: id}, receiptPeer{id: id}, &server.Message{MessageID: &mid}, "notify", at, func(key string) error {
		ran = true
		if key == "" {
			t.Fatal("missing idempotency key")
		}
		if _, _, e := devices.Events().AppendKeyed("default", "lwm2m.notification", "e", key, json.RawMessage(`{}`)); e != nil {
			t.Fatal(e)
		}
		return errors.New("injected post-append failure")
	})
	if !ran || processErr != nil || outcome != "error" {
		t.Fatalf("ran=%v err=%v outcome=%q", ran, processErr, outcome)
	}
	// Close handles without closing the run or flushing its volatile gaps.
	if err = hook.Close(); err != nil {
		t.Fatal(err)
	}
	if err = devices.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := admission.OpenSQLiteBindingStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if _, err = reopened.OpenRun(ctx); err != nil {
		t.Fatal(err)
	}
	gaps, err := reopened.ReceiptGaps(ctx, "default", at, at)
	if err != nil || len(gaps) == 0 {
		t.Fatalf("gaps=%v err=%v", gaps, err)
	}
	assertRecoveredCoverageIncomplete(t, reopened, at)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var events, receipts, pending int
	for _, q := range []struct {
		query string
		dest  *int
	}{
		{`SELECT count(*) FROM events WHERE type='lwm2m.notification'`, &events},
		{`SELECT count(*) FROM admission_uplink_receipts WHERE kind='effect_completed'`, &receipts},
		{`SELECT count(*) FROM notify_pending_receipts`, &pending},
	} {
		if err := db.QueryRow(q.query).Scan(q.dest); err != nil {
			t.Fatal(err)
		}
	}
	if events != 1 || receipts != 0 || pending != 1 {
		t.Fatalf("events=%d completed=%d pending=%d", events, receipts, pending)
	}
}
