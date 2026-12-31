package server

import (
	"container/list"
	"time"
)

const replayLifetime = 247 * time.Second
const replayLimit = 1024

type replayEntry struct {
	key          [32]byte
	registration *Registration
	at           time.Time
}

// replayCache holds committed Register exchanges. order lists the entries
// oldest first, so expiry and eviction only touch the entries they remove.
// Callers hold their own lock and must pass put non-decreasing times. The zero
// value is empty and ready to use.
type replayCache struct {
	entries map[[32]byte]*list.Element
	order   list.List // of replayEntry
}

func (c *replayCache) get(key [32]byte) (replayEntry, bool) {
	e, ok := c.entries[key]
	if !ok {
		return replayEntry{}, false
	}
	return e.Value.(replayEntry), true
}

func (c *replayCache) remove(key [32]byte) {
	if e, ok := c.entries[key]; ok {
		c.order.Remove(e)
		delete(c.entries, key)
	}
}

// oldest returns the entry that expires first.
func (c *replayCache) oldest() (replayEntry, bool) {
	e := c.order.Front()
	if e == nil {
		return replayEntry{}, false
	}
	return e.Value.(replayEntry), true
}

// prune drops the entries that are at least ttl old.
func (c *replayCache) prune(now time.Time, ttl time.Duration) {
	for {
		entry, ok := c.oldest()
		if !ok || now.Before(entry.at.Add(ttl)) {
			return
		}
		c.remove(entry.key)
	}
}

// put stores or refreshes key, evicting the oldest entry when the cache is full.
func (c *replayCache) put(key [32]byte, r *Registration, now time.Time) {
	if len(c.entries) >= replayLimit {
		if entry, ok := c.oldest(); ok {
			c.remove(entry.key)
		}
	}
	c.remove(key)
	if c.entries == nil {
		c.entries = make(map[[32]byte]*list.Element)
	}
	c.entries[key] = c.order.PushBack(replayEntry{key: key, registration: r, at: now})
}
