package main

import (
	"container/list"
	"net"
	"sync"
	"time"

	"github.com/fiumaralabs/lwm2m/internal/obs"
)

const conExchangeLifetime = 247 * time.Second

type conKey struct {
	peer string
	mid  uint16
}

type conEntry struct {
	key     conKey
	expires time.Time
}

type conTracker struct {
	mu       sync.Mutex
	capacity int
	entries  map[conKey]*list.Element
	lru      list.List
	now      func() time.Time
}

func newCONTracker(capacity int) *conTracker {
	return &conTracker{capacity: capacity, entries: make(map[conKey]*list.Element), now: time.Now}
}

func (t *conTracker) observe(peer net.Addr, mid uint16) {
	key := conKey{peer: peer.Network() + ":" + peer.String(), mid: mid}
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now()
	if elem := t.entries[key]; elem != nil {
		if now.Before(elem.Value.(conEntry).expires) {
			t.lru.MoveToFront(elem)
			obs.Process.InboundCONDuplicate()
			return
		}
		t.lru.Remove(elem)
		delete(t.entries, key)
	}
	if t.capacity <= 0 {
		return
	}
	if t.lru.Len() >= t.capacity {
		old := t.lru.Back()
		delete(t.entries, old.Value.(conEntry).key)
		t.lru.Remove(old)
	}
	t.entries[key] = t.lru.PushFront(conEntry{key: key, expires: now.Add(conExchangeLifetime)})
}
