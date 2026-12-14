package main

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store"
	"github.com/fiumaralabs/lwm2m/store/memory"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
)

type trackedMemoryPending struct {
	memory.Devices
	tenant, identity, exchange string
}

func (s *trackedMemoryPending) PendingUplink(ctx context.Context, tenant, identity, exchange string, at time.Time) (time.Time, error) {
	s.tenant, s.identity, s.exchange = tenant, identity, exchange
	return s.Devices.PendingUplink(ctx, tenant, identity, exchange, at)
}

func TestMemoryPendingNotifyRetryAndExpiry(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	db, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	hook, err := buildAdmissionHook(admissionSettings{URL: "https://example.com/v1/admission-decisions", Timeout: time.Second, RequestKeyRef: "request", ResponseKeyRef: "response"}, "sqlite:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer hook.Close()
	openReceiptRunForTest(t, hook)
	st := newAdmittingRegistrations(db.Registrations(), hook)
	pending := &trackedMemoryPending{}
	st.pendingReceipts = pending
	id := server.Identity{Mode: server.ModePSK, PSKIdentity: "test-id"}
	identity, err := admissionIdentity("e", id)
	if err != nil {
		t.Fatal(err)
	}
	if err = hook.bindings.GrandfatherIdentities(context.Background(), "default", []string{identity}); err != nil {
		t.Fatal(err)
	}
	events := &memory.Events{}
	reg := &server.Registration{Endpoint: "e", Identity: id}
	mid := uint16(42)
	msg := &server.Message{MessageID: &mid}
	at := time.Now().UTC().Truncate(time.Second)
	calls := 0
	effect := func(key string) error {
		calls++
		_, found, err := pending.LookupPendingUplink(context.Background(), pending.tenant, pending.identity, pending.exchange, at)
		if err != nil || !found {
			t.Fatalf("effect ran without memory pending receipt: found=%v err=%v", found, err)
		}
		if key == "" {
			t.Fatal("missing receipt key")
		}
		_, _, err = events.AppendKeyed("default", "lwm2m.notification", "e", key, json.RawMessage(`{}`))
		if err != nil {
			return err
		}
		if calls == 1 {
			return errors.New("injected post-append failure")
		}
		return nil
	}
	for _, tc := range []struct {
		offset  time.Duration
		outcome string
		count   int
	}{
		{0, "error", 1}, {time.Second, "recorded", 1}, {2 * time.Second, "duplicate", 1}, {247 * time.Second, "recorded", 2},
	} {
		_, err, outcome := st.ProcessUplinkKeyed(reg, receiptPeer{id: id}, msg, "notify", at.Add(tc.offset), effect)
		if err != nil || outcome != tc.outcome {
			t.Fatalf("at %v: outcome=%q err=%v", tc.offset, outcome, err)
		}
		got, _, err := events.List("default", store.EventFilter{Limit: 10})
		if err != nil || len(got) != tc.count {
			t.Fatalf("at %v: events=%d err=%v", tc.offset, len(got), err)
		}
		_, found, err := pending.LookupPendingUplink(context.Background(), pending.tenant, pending.identity, pending.exchange, at.Add(tc.offset))
		if err != nil || found != (tc.outcome == "error") {
			t.Fatalf("at %v: pending=%v err=%v", tc.offset, found, err)
		}
	}
}
