package coapudp

import (
	"bytes"
	"math/rand/v2"
	"testing"
)

const second tick = 10

// handle is what a listener does with a message that is handled at once. It
// reports whether the message had an effect.
func (d *dedup) handle(mid uint16, now tick, b []byte) bool {
	if s, _, _ := d.find(mid, now); s != unseen {
		return false
	}
	d.start(mid, false, now)
	d.finish(mid, b)
	return true
}

// check compares the memory in use with what it should be.
func (d *dedup) check(t *testing.T) {
	t.Helper()
	n := 0
	for _, r := range d.replies {
		n += r.size()
	}
	if n != d.bytes || n > maxReplyBytes || len(d.replies) > maxReplies {
		t.Fatalf("%d replies with %d bytes, counted as %d", len(d.replies), n, d.bytes)
	}
}

func TestDedupStates(t *testing.T) {
	var d dedup
	now := 1000 * second
	expect := func(what string, mid uint16, s state, notification bool, reply string) {
		t.Helper()
		gs, gn, gr := d.find(mid, now)
		if gs != s || gn != notification || string(gr) != reply {
			t.Errorf("%s: %v %v %q, want %v %v %q", what, gs, gn, gr, s, notification, reply)
		}
	}
	expect("new", 1, unseen, false, "")
	d.start(1, false, now)
	expect("queued", 1, inProgress, false, "")
	d.finish(1, []byte("r"))
	expect("answered", 1, finished, false, "r")
	d.start(2, true, now)
	expect("notification queued", 2, inProgress, true, "")
	d.finish(2, nil)
	expect("notification stored", 2, finished, true, "")
	d.start(3, true, now)
	d.forget(3)
	expect("notification not stored", 3, unseen, false, "")
	d.dropOldReplies(now)
	expect("reply dropped", 1, finished, false, "")
	now += lifetime
	expect("at the end of the lifetime", 1, finished, false, "")
	now++
	expect("after the lifetime", 1, unseen, false, "")
}

// A message whose handler runs for longer than the lifetime is not forgotten
// meanwhile, in either layout.
func TestDedupSlowHandler(t *testing.T) {
	for _, before := range []int{0, 2 * maxIDs} {
		var d dedup
		now := 1000 * second
		for i := range before {
			d.handle(uint16(i), now, nil)
		}
		d.start(60000, false, now)
		for range 400 {
			now += second
			if s, _, _ := d.find(60000, now); s != inProgress {
				t.Fatalf("after %d earlier messages: state %v while it is being handled", before, s)
			}
			d.shrink(now)
		}
		d.finish(60000, []byte("late"))
		if s, _, _ := d.find(60000, now); s != unseen {
			t.Errorf("after %d earlier messages: state %v after the handler and the lifetime", before, s)
		}
		d.check(t)
	}
}

// Replies are dropped before IDs, the oldest first.
func TestDedupReplyLimits(t *testing.T) {
	var d dedup
	for i := range 100 {
		d.handle(uint16(i), 1000, []byte{byte(i)})
		d.check(t)
	}
	for i := range 100 {
		s, _, r := d.find(uint16(i), 1000)
		if s != finished || (r != nil) != (i >= 100-maxReplies) {
			t.Errorf("message %d: state %v, reply %v", i, s, r)
		}
	}
	d.handle(200, 1000, make([]byte, 3000))
	if _, _, r := d.find(200, 1000); len(r) != 3000 || d.bytes > maxReplyBytes {
		t.Errorf("large reply of %d bytes kept, %d in total", len(r), d.bytes)
	}
	d.handle(201, 1000, make([]byte, maxReplyBytes))
	if s, _, r := d.find(201, 1000); s != finished || r != nil {
		t.Errorf("state %v with a reply of %d bytes, which is over the limit", s, len(r))
	}
}

// An ID that is used again after its lifetime gets its own reply.
func TestDedupReusedID(t *testing.T) {
	var d dedup
	d.handle(7, 1000, []byte("old"))
	now := 1000 + lifetime + 1
	if !d.handle(7, now, []byte("new")) {
		t.Fatal("not handled again after the lifetime")
	}
	if _, _, r := d.find(7, now); string(r) != "new" {
		t.Errorf("reply %q, want that of the second message", r)
	}
	d.check(t)
}

// The bitmaps forget an ID up to 31 s before its reply expires. A new message
// with that ID then gets its own reply, not the old one.
func TestDedupReusedIDInBitmaps(t *testing.T) {
	var d dedup
	at := 100*periodLength - 1 // the end of a period
	for i := range maxIDs + 1 {
		d.handle(uint16(i), at, nil)
	}
	if d.maps == nil {
		t.Fatal("no bitmaps, so this test shows nothing")
	}
	d.handle(5000, at, []byte("old"))
	now := at + 7*periodLength + 1
	if now.since(at) >= int32(lifetime) || len(d.replies) != 1 {
		t.Fatal("the old reply has expired, so this test shows nothing")
	}
	if !d.handle(5000, now, []byte("new")) {
		t.Fatal("the ID is not forgotten yet")
	}
	if _, _, r := d.find(5000, now); string(r) != "new" {
		t.Errorf("reply %q, want that of the second message", r)
	}
	d.check(t)
}

// Random traffic at several rates, compared with a list of every message: a
// copy within 216 s never has a second effect, and a new message is not taken
// for a copy once an ID has not been used for 248 s. The peer's memory stays
// under its limit.
func TestDedupAgainstModel(t *testing.T) {
	for _, tc := range []struct {
		name string
		gap  tick // at most, between messages
		maps bool
	}{{"slow", 200, false}, {"8 per second", 3, true}, {"fast", 0, true}} {
		t.Run(tc.name, func(t *testing.T) {
			seed := rand.Uint64()
			rng := rand.New(rand.NewPCG(seed, 0))
			var d dedup
			last := map[uint16]tick{} // latest effect
			now, mid, maps := tick(5000), uint16(rng.Uint32()), false
			for i := range 30000 {
				now += tick(rng.IntN(int(tc.gap) + 1))
				if tc.gap == 0 && i%100 == 0 {
					now++
				}
				m := mid
				if rng.IntN(3) == 0 {
					m -= uint16(rng.IntN(5000)) // a copy, perhaps of a very old one
				} else {
					mid++
					m = mid
				}
				before := d.size()
				grown := d.growth(now)
				s, _, _ := d.find(m, now)
				at, seen := last[m]
				switch age := now - at; {
				case s == unseen && seen && age < 2160:
					t.Fatalf("seed %d, message %d: a copy after %d ticks would have a second effect", seed, i, age)
				case s != unseen && (!seen || age > 2480):
					t.Fatalf("seed %d, message %d: refused, last used %d ticks ago (%v)", seed, i, age, seen)
				}
				if s == unseen {
					d.start(m, false, now)
					if got := d.size(); got > before+grown {
						t.Fatalf("seed %d: uses %d bytes, had %d and asked for %d", seed, got, before, grown)
					}
					d.finish(m, bytes.Repeat([]byte{1}, rng.IntN(200)))
					last[m] = now
				}
				d.check(t)
				maps = maps || d.maps != nil
				if d.size() > 77<<10 {
					t.Fatalf("seed %d: %d bytes", seed, d.size())
				}
			}
			if maps != tc.maps {
				t.Errorf("used bitmaps: %v, want %v", maps, tc.maps)
			}
			if d.shrink(now + 2*lifetime); d.size() != 0 {
				t.Errorf("%d bytes left after everything has expired", d.size())
			}
		})
	}
}

func TestMemory(t *testing.T) {
	m := memory{max: [2]int64{100, 40}}
	if !m.take(true, 40) || m.take(true, 1) {
		t.Error("unregistered peers: want 40 bytes and no more")
	}
	if !m.take(false, 60) || m.take(false, 1) {
		t.Error("registered peers: want the other 60 bytes and no more")
	}
	m.move(false, 40, 0) // it registers
	if m.take(true, 1) {
		t.Error("the total is not respected")
	}
	m.add(false, -50, 0)
	if !m.take(true, 40) || m.take(true, 1) {
		t.Error("after a registration: want 40 bytes for unregistered peers")
	}
	if u := [2]int64{m.used[0].Load(), m.used[1].Load()}; u != [2]int64{90, 40} {
		t.Errorf("used %v, want 90 and 40", u)
	}
}
