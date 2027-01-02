package main

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/link"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

type observeRecoveryPeer struct {
	receiptPeer
	token []byte
}

func (p *observeRecoveryPeer) Exchange(_ context.Context, req *server.Message) (*server.Message, error) {
	p.token = append([]byte(nil), req.Token...)
	return &server.Message{Code: codes.Content}, nil
}

func TestLegacyNotifyReceiptRestartWithObservation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	id := server.Identity{Mode: server.ModePSK, PSKIdentity: "test-id"}
	now := time.Now()
	devices, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	devices.Registrations().Add(&server.Registration{ID: "r", Endpoint: "e", Version: "1.1", Identity: id, LastUpdate: now, Lifetime: time.Hour, Objects: []link.Object{{ID: 3}}})
	devices.Close()
	events := 0
	start := func() (*admittingRegistrations, *server.Server, func()) {
		devices, err := sqlite.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		hook, err := buildAdmissionHook(admissionSettings{URL: "https://example.com/v1/admission-decisions", Timeout: time.Second, RequestKeyRef: "UNSET_REQUEST_KEY", ResponseKeyRef: "UNSET_RESPONSE_KEY"}, "sqlite:"+path)
		if err != nil {
			t.Fatal(err)
		}
		openReceiptRunForTest(t, hook)
		st := newAdmittingRegistrations(devices.Registrations(), hook)
		s := server.New(server.Config{Store: st, OnEvent: func(e server.Event) {
			if n, ok := e.(server.Notification); ok {
				if len(n.Response.Nodes) != 1 || !n.Response.Nodes[0].Value.Equal(lwm2m.String("value")) {
					t.Errorf("notification=%+v", n.Response)
				}
				events++
			}
		}})
		putPSK(t, s, "e", id)
		return st, s, func() { s.Close(); hook.Close(); devices.Close() }
	}
	peer := &observeRecoveryPeer{receiptPeer: receiptPeer{id: id}}
	mid := uint16(42)
	st, _, stop := start()
	reg, _ := st.ByID("r")
	if fresh, err := st.RecordUplink(reg, peer, &server.Message{MessageID: &mid}, "notify", now); err != nil || !fresh {
		t.Fatalf("legacy receipt: %v %v", fresh, err)
	}
	stop()
	_, s, stop := start()
	observe := func(s *server.Server) {
		resp, after := s.HandleUplink(peer, &server.Message{Code: codes.POST, Path: "/rd/r", Query: []string{"lt=3600"}})
		if after != nil {
			after()
		}
		if resp.Code != codes.Changed {
			t.Fatalf("update: %+v", resp)
		}
		_, response, err := s.Observe(context.Background(), "e", lwm2m.MustParsePath("/3/0/0"), server.ObserveOptions{})
		if err != nil || !response.Success() {
			t.Fatalf("observe: %+v %v", response, err)
		}
	}
	observe(s)
	cf := lwm2m.FormatText
	seq := uint32(1)
	msg := &server.Message{Code: codes.Content, Token: peer.token, MessageID: &mid, Observe: &seq, Format: &cf, Payload: []byte("value")}
	for i := 0; i < 2; i++ {
		if err := s.AcceptNotification(peer, msg); err != nil {
			t.Fatal(err)
		}
		if events != 1 {
			t.Fatalf("notify %d: events=%d, want one", i, events)
		}
	}
	stop()
	_, s, stop = start()
	defer stop()
	// Observations are not persisted; recreate one with a new token. The peer
	// and MID still identify the completed exchange across the store restart.
	observe(s)
	msg.Token = peer.token
	if err := s.AcceptNotification(peer, msg); err != nil {
		t.Fatal(err)
	}
	if events != 1 {
		t.Fatalf("post-restart duplicate: events=%d, want one", events)
	}
}
