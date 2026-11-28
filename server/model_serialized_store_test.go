package server

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/model"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

type serializedModelStore struct{ *MemoryStore }

func serializedRegistration(r *Registration) *Registration {
	copy := *r
	copy.Addr = nil
	data, err := json.Marshal(&copy)
	if err != nil {
		panic(err)
	}
	var result Registration
	if err := json.Unmarshal(data, &result); err != nil {
		panic(err)
	}
	return &result
}
func (s *serializedModelStore) Add(r *Registration) *Registration {
	return s.MemoryStore.Add(serializedRegistration(r))
}
func (s *serializedModelStore) Update(r *Registration) bool {
	return s.MemoryStore.Update(serializedRegistration(r))
}

func TestModelsEvictedWithSerializedStore(t *testing.T) {
	models := NewModels(model.Default())
	store := &serializedModelStore{NewMemoryStore()}
	var eventReg *Registration
	s := New(Config{Store: store, ExpiryCheck: time.Hour, OnEvent: func(e Event) {
		if e, ok := e.(Registered); ok {
			eventReg = e.Registration
			models.Schema(eventReg)
		}
	}})
	defer s.Close()
	peer := exchangePeer{addr: "192.0.2.1"}
	send := func(m *Message) *Message {
		t.Helper()
		result, after := s.HandleUplink(peer, m)
		if after != nil {
			after()
		}
		return result
	}
	for i := 0; i < 10; i++ {
		result := send(&Message{Code: codes.POST, Path: "/rd", Query: []string{fmt.Sprintf("ep=node-%d", i), "lt=600", "lwm2m=1.1"}, Payload: []byte("</3/0>")})
		if result.Code != codes.Created {
			t.Fatalf("register: %v", result.Code)
		}
		id := result.Location[1]
		if _, ok := models.cache.Load(id); !ok {
			t.Fatal("registered event did not populate cache")
		}
		result = send(&Message{Code: codes.POST, Path: "/rd/" + id, Payload: []byte("</1/0>")})
		if result.Code != codes.Changed {
			t.Fatalf("update: %v", result.Code)
		}
		result = send(&Message{Code: codes.DELETE, Path: "/rd/" + id})
		if result.Code != codes.Deleted {
			t.Fatalf("deregister: %v", result.Code)
		}
		if _, ok := models.cache.Load(id); ok {
			t.Fatal("ended registration remains cached")
		}
		models.Schema(eventReg)
		if _, ok := models.cache.Load(id); ok {
			t.Fatal("ended event registration resurrected cache")
		}
	}
	s.modelStates.Range(func(key, _ any) bool { t.Errorf("ended registration state remains: %v", key); return true })
}
