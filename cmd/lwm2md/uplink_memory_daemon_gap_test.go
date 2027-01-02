package main

import (
	"context"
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

func TestMemoryDaemonNotifyHasReceiptKey(t *testing.T) {
	id := server.Identity{Mode: server.ModePSK, PSKIdentity: "test-id"}
	regs := server.NewMemoryStore()
	regs.Add(&server.Registration{ID: "r", Endpoint: "e", Version: "1.1", Identity: id, LastUpdate: time.Now(), Lifetime: time.Hour, Objects: []link.Object{{ID: 3}}})
	var keys []string
	srv, _, executor, dispatcher := newDaemon(server.Config{Store: regs, OnEvent: func(e server.Event) {
		if n, ok := e.(server.Notification); ok {
			keys = append(keys, n.ReceiptKey)
		}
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
	cf := lwm2m.FormatText
	mid := uint16(42)
	seq := uint32(1)
	if err := srv.AcceptNotification(peer, &server.Message{Code: codes.Content, Token: peer.token, MessageID: &mid, Observe: &seq, Format: &cf, Payload: []byte("value")}); err != nil {
		t.Fatal(err)
	}
	if len(keys) != 1 || keys[0] == "" {
		t.Fatalf("memory daemon notify receipt keys = %q, want a stable nonempty receipt key", keys)
	}
}
