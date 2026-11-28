package server

import (
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/model"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

func TestModelsSerializedStoreReplacementAndExpiry(t *testing.T) {
	now := time.Unix(1700000000, 0)
	models := NewModels(model.Default())
	var events []*Registration
	s := New(Config{Store: &serializedModelStore{NewMemoryStore()}, Now: func() time.Time { return now }, ExpiryCheck: time.Hour, OnEvent: func(e Event) {
		if e, ok := e.(Registered); ok {
			events = append(events, e.Registration)
			models.Schema(e.Registration)
		}
	}})
	defer s.Close()
	peer := exchangePeer{addr: "192.0.2.1"}
	register := func() string {
		t.Helper()
		result, after := s.HandleUplink(peer, &Message{Code: codes.POST, Path: "/rd", Query: []string{"ep=node", "lt=1", "lwm2m=1.1"}, Payload: []byte("</3/0>")})
		if result.Code != codes.Created {
			t.Fatalf("register: %v", result.Code)
		}
		if after != nil {
			after()
		}
		return result.Location[1]
	}
	oldID := register()
	newID := register()
	if _, ok := models.cache.Load(oldID); ok {
		t.Fatal("replaced registration remains cached")
	}
	models.Schema(events[0])
	if _, ok := models.cache.Load(oldID); ok {
		t.Fatal("replaced registration resurrected cache")
	}
	now = now.Add(2 * time.Second)
	s.expireNow()
	if _, ok := models.cache.Load(newID); ok {
		t.Fatal("expired registration remains cached")
	}
	models.Schema(events[1])
	if _, ok := models.cache.Load(newID); ok {
		t.Fatal("expired registration resurrected cache")
	}
	s.modelStates.Range(func(key, _ any) bool { t.Errorf("ended registration state remains: %v", key); return true })
}
