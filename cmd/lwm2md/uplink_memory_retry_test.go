package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/apiv1"
	"github.com/fiumaralabs/lwm2m/leshanapi"
	"github.com/fiumaralabs/lwm2m/link"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store/memory"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

func TestMemoryNotifyFailureRetryAndExpiry(t *testing.T) {
	now := time.Unix(1700000000, 0)
	id := server.Identity{Mode: server.ModePSK, PSKIdentity: "test-id"}
	regs := server.NewMemoryStore()
	regs.Add(&server.Registration{ID: "r", Endpoint: "e", Version: "1.1", Identity: id, LastUpdate: now, Lifetime: time.Hour, Objects: []link.Object{{ID: 3}}})
	var keys []string
	fail := true
	srv, _, executor, dispatcher := newDaemon(server.Config{Store: regs, Now: func() time.Time { return now }, OnNotificationPersist: func(n server.Notification) error {
		keys = append(keys, n.ReceiptKey)
		if fail {
			return errors.New("injected persistence failure")
		}
		return nil
	}}, leshanapi.New(leshanapi.Options{}), apiv1.Keys{}, &memory.Devices{})
	putPSK(t, srv, "e", id)
	defer srv.Close()
	defer executor.Close()
	defer dispatcher.Close()
	peer := &observeRecoveryPeer{receiptPeer: receiptPeer{id: id}}
	resp, after := srv.HandleUplink(peer, &server.Message{Code: codes.POST, Path: "/rd/r", Query: []string{"lt=3600"}})
	if after != nil {
		after()
	}
	if resp == nil || resp.Code != codes.Changed {
		t.Fatalf("update: %v", resp)
	}
	_, response, err := srv.Observe(context.Background(), "e", lwm2m.MustParsePath("/3/0/0"), server.ObserveOptions{})
	if err != nil || !response.Success() {
		t.Fatalf("observe: %v %v", response, err)
	}
	cf, mid, seq := lwm2m.FormatText, uint16(42), uint32(1)
	msg := &server.Message{Code: codes.Content, Token: peer.token, MessageID: &mid, Observe: &seq, Format: &cf, Payload: []byte("value")}
	var outcomes []string
	srv.SetUplinkCompletionHookForTest(func(c server.UplinkCompletion) { outcomes = append(outcomes, c.Outcome) })
	defer srv.SetUplinkCompletionHookForTest(nil)
	if err := srv.AcceptNotification(peer, msg); err == nil {
		t.Fatal("expected persistence failure")
	}
	fail = false
	now = now.Add(time.Second)
	if err := srv.AcceptNotification(peer, msg); err != nil {
		t.Fatal(err)
	}
	if len(keys) != 2 || keys[0] == "" || keys[0] != keys[1] {
		t.Fatalf("retry keys: %q", keys)
	}
	seq++
	if err := srv.AcceptNotification(peer, msg); err != nil {
		t.Fatal(err)
	}
	if len(keys) != 2 {
		t.Fatalf("duplicate produced effect: %q", keys)
	}
	now = now.Add(246 * time.Second)
	if err := srv.AcceptNotification(peer, msg); err != nil {
		t.Fatal(err)
	}
	if len(keys) != 3 || keys[2] == keys[0] {
		t.Fatalf("expired exchange keys: %q", keys)
	}
	if len(outcomes) != 4 || outcomes[0] != "error" || outcomes[1] != "recorded" || outcomes[2] != "duplicate" || outcomes[3] != "recorded" {
		t.Fatalf("outcomes: %v", outcomes)
	}
	mid++
	seq++
	fail = true
	if err := srv.AcceptNotification(peer, msg); err == nil {
		t.Fatal("expected persistence failure")
	}
	staleKey := keys[len(keys)-1]
	now = now.Add(247 * time.Second)
	fail = false
	if err := srv.AcceptNotification(peer, msg); err != nil {
		t.Fatal(err)
	}
	if keys[len(keys)-1] == staleKey {
		t.Fatalf("expired pending exchange retained key %q", staleKey)
	}
}
