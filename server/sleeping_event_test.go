package server

import (
	"testing"
	"time"
)

func TestQueueDelayedReleasePreservesPresenceOrder(t *testing.T) {
	const awake = 30 * time.Millisecond
	events := make(chan Event, 4)
	s := New(Config{QueueAwake: awake, OnEvent: func(e Event) { events <- e }})
	t.Cleanup(func() { _ = s.Close() })
	reg := &Registration{ID: "delayed", Endpoint: "delayed", QueueMode: true}
	s.store.Add(reg)
	wasAsleep := s.queues.markAwake(reg)
	time.Sleep(awake * 3)
	s.queues.release(reg, wasAsleep)
	for _, want := range []string{"awake", "sleeping"} {
		select {
		case event := <-events:
			switch event.(type) {
			case Awake:
				if want != "awake" {
					t.Fatalf("got Awake, want %s", want)
				}
			case Sleeping:
				if want != "sleeping" {
					t.Fatalf("got Sleeping, want %s", want)
				}
			default:
				t.Fatalf("unexpected event %T", event)
			}
		case <-time.After(time.Second):
			t.Fatalf("missing %s event", want)
		}
	}
}

func TestQueueSleepingTimer(t *testing.T) {
	const awake = 80 * time.Millisecond
	events := make(chan Event, 16)
	s := New(Config{QueueAwake: awake, OnEvent: func(e Event) { events <- e }})
	t.Cleanup(func() { _ = s.Close() })
	reg := &Registration{ID: "sleep", Endpoint: "sleep", QueueMode: true}
	s.store.Add(reg)
	s.queues.markAwake(reg)
	time.Sleep(awake / 2)
	s.queues.markAwake(reg)
	select {
	case e := <-events:
		t.Fatalf("early event: %T", e)
	case <-time.After(awake * 3 / 4):
	}
	select {
	case e := <-events:
		sleeping, ok := e.(Sleeping)
		if !ok || sleeping.Registration.ID != reg.ID {
			t.Fatalf("event: %#v", e)
		}
	case <-time.After(time.Second):
		t.Fatal("missing Sleeping event")
	}
	normal := &Registration{ID: "normal", Endpoint: "normal"}
	s.store.Add(normal)
	s.queues.markAwake(normal)
	gone := &Registration{ID: "gone", Endpoint: "gone", QueueMode: true}
	s.store.Add(gone)
	s.queues.markAwake(gone)
	cq := s.queues.get(gone.ID)
	s.store.Remove(gone.ID)
	s.queues.drop(gone.ID)
	cq.mu.Lock()
	if cq.timer != nil {
		t.Fatal("timer retained after deregistration")
	}
	cq.mu.Unlock()
	select {
	case e := <-events:
		t.Fatalf("unexpected event: %#v", e)
	case <-time.After(awake * 2):
	}
}

func TestQueueSleepingTimerStopsOnClose(t *testing.T) {
	events := make(chan Event, 1)
	s := New(Config{QueueAwake: 80 * time.Millisecond, OnEvent: func(e Event) { events <- e }})
	reg := &Registration{ID: "close", Endpoint: "close", QueueMode: true}
	s.store.Add(reg)
	s.queues.markAwake(reg)
	cq := s.queues.get(reg.ID)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	cq.mu.Lock()
	if cq.timer != nil {
		t.Fatal("timer retained after shutdown")
	}
	cq.mu.Unlock()
	select {
	case e := <-events:
		t.Fatalf("event after close: %#v", e)
	case <-time.After(160 * time.Millisecond):
	}
}
