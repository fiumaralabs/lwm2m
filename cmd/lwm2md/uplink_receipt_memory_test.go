package main

import (
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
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

func TestMemoryStoreUplinkReceiptDefaultOff(t *testing.T) {
	hook, err := buildAdmissionHook(admissionSettings{}, "memory")
	if err != nil || hook != nil {
		t.Fatalf("disabled admission hook = %v, %v", hook, err)
	}
	store := server.NewMemoryStore()
	if _, ok := any(store).(server.UplinkRecorder); ok {
		t.Fatal("memory store unexpectedly claims receipt recording")
	}
	if _, ok := any(store).(server.ErrorAwareUplinkEffectRecorder); ok {
		t.Fatal("memory store unexpectedly claims effect recording")
	}
	if _, ok := any(store).(server.UplinkEffectRecorder); ok {
		t.Fatal("memory store unexpectedly claims legacy effect recording")
	}
	id := server.Identity{Mode: server.ModePSK, PSKIdentity: "test"}
	store.Add(&server.Registration{ID: "r", Endpoint: "e", Identity: id, LastUpdate: time.Now(), Lifetime: time.Hour, Objects: []link.Object{{ID: 3}}})
	effects := 0
	s := server.New(server.Config{Store: store, OnSendPersist: func(server.SendReceived) error { effects++; return nil }})
	putPSK(t, s, "e", id)
	defer s.Close()
	var completions []server.UplinkCompletion
	s.SetUplinkCompletionHookForTest(func(c server.UplinkCompletion) { completions = append(completions, c) })
	defer s.SetUplinkCompletionHookForTest(nil)
	cf := lwm2m.FormatSenMLJSON
	mid := uint16(42)
	msg := &server.Message{Code: codes.POST, Path: "/dp", MessageID: &mid, Format: &cf, Payload: []byte(`[{"n":"/3/0/0","vs":"value"}]`)}
	resp, after := s.HandleUplink(receiptPeer{id: id}, msg)
	if resp == nil || resp.Code != codes.Changed {
		t.Fatalf("send response = %v, want Changed", resp)
	}
	after()
	if effects != 1 || len(completions) != 1 || completions[0].Outcome != "default_off" {
		t.Fatalf("effects=%d completions=%+v, want one effect and default_off without receipt coverage", effects, completions)
	}

	keys, err := apiv1.LoadKeys(strings.NewReader(fmt.Sprintf("key_test sha256:%x devices:read", sha256.Sum256([]byte("lwm_test_secret")))))
	if err != nil {
		t.Fatal(err)
	}
	daemon, handler, executor, dispatcher := newDaemon(server.Config{Store: store}, leshanapi.New(leshanapi.Options{}), keys, &memory.Devices{})
	putPSK(t, daemon, "e", id)
	defer daemon.Close()
	defer executor.Close()
	defer dispatcher.Close()
	for _, path := range []string{"/v1/uplink-receipt-gaps?from=2026-01-01T00:00:00Z&to=2026-01-02T00:00:00Z", "/v1/uplink-receipt-coverage?from=2026-01-01T00:00:00Z&to=2026-01-02T00:00:00Z"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer lwm_test_secret")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != http.StatusNotFound {
			t.Errorf("%s: status=%d body=%s, want unsupported", path, w.Code, w.Body.String())
		}
	}
}
