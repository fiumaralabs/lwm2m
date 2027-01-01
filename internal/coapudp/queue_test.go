package coapudp

import (
	"fmt"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// bench is a queue whose handlers wait until they are released.
type bench struct {
	*queue
	mu      sync.Mutex
	running map[string]chan struct{} // by label
	order   []string
	labels  map[*task]string
	peak    [classes]int
	now     [classes]int
}

func newBench(l limits) *bench {
	b := &bench{running: map[string]chan struct{}{}, labels: map[*task]string{}}
	b.queue = &queue{limits: l, lines: map[lineKey]*line{}}
	b.run = func(t *task) {
		release := make(chan struct{})
		b.mu.Lock()
		b.now[t.class]++
		b.peak[t.class] = max(b.peak[t.class], b.now[t.class])
		b.running[b.labels[t]] = release
		b.order = append(b.order, b.labels[t])
		b.mu.Unlock()
		<-release
		b.mu.Lock()
		b.now[t.class]--
		b.mu.Unlock()
	}
	return b
}

// send queues a message with a label.
func (b *bench) send(label string, p *Peer, c class, name string) refusal {
	t := &task{peer: p, class: c}
	b.mu.Lock()
	b.labels[t] = label
	b.mu.Unlock()
	return b.add(t, name)
}

// finish lets the handlers with these labels return.
func (b *bench) finish(labels ...string) {
	for _, l := range labels {
		b.mu.Lock()
		c := b.running[l]
		delete(b.running, l)
		b.mu.Unlock()
		close(c)
		synctest.Wait()
	}
}

func (b *bench) expect(t *testing.T, what string, want ...string) {
	t.Helper()
	synctest.Wait()
	b.mu.Lock()
	defer b.mu.Unlock()
	var got []string
	for l := range b.running {
		got = append(got, l)
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("%s: running %v, want %v", what, got, want)
	}
}

// drain releases everything, then checks that nothing is left and closes.
func (b *bench) drain(t *testing.T) {
	t.Helper()
	for {
		synctest.Wait()
		b.mu.Lock()
		var l []string
		for k := range b.running {
			l = append(l, k)
		}
		b.mu.Unlock()
		if len(l) == 0 {
			break
		}
		b.finish(l...)
	}
	b.queue.mu.Lock()
	if len(b.lines) != 0 || b.waiting != [classes]int{} || b.queue.running != [classes]int{} {
		t.Errorf("left: %d lines, %v waiting, %v running", len(b.lines), b.waiting, b.queue.running)
	}
	b.queue.mu.Unlock()
	b.close()
	b.wait()
}

// Messages of a peer are handled one at a time and in order, and one peer holds
// at most one worker and 16 places.
func TestQueueOrderPerPeer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(defaultLimits(64))
		p := &Peer{}
		for i := range 17 {
			if r := b.send(fmt.Sprint(i+10), p, established, ""); r != queuedOK {
				t.Fatalf("message %d: %s", i, r)
			}
		}
		if r := b.send("x", p, established, ""); r != peerFull {
			t.Errorf("17 waiting: %q, want %q", r, peerFull)
		}
		b.expect(t, "one device", "10")
		b.drain(t)
		if !slices.IsSorted(b.order) || len(b.order) != 17 {
			t.Errorf("order %v", b.order)
		}
	})
}

// A name has one worker and 4 places, whatever its class, and other names are
// served in between.
func TestQueueOneWorkerPerName(t *testing.T) {
	for _, c := range []class{admission, fresh, established} {
		synctest.Test(t, func(t *testing.T) {
			b := newBench(defaultLimits(1))
			for i := range 5 {
				if r := b.send(fmt.Sprint("busy", i), &Peer{}, c, "busy"); r != queuedOK {
					t.Fatalf("message %d: %s", i, r)
				}
			}
			if r := b.send("x", &Peer{}, c, "busy"); r != nameFull {
				t.Errorf("4 waiting: %q, want %q", r, nameFull)
			}
			b.send("other", &Peer{}, c, "other")
			if c == admission { // one worker in all
				b.expect(t, "busy name first", "busy0")
				b.finish("busy0")
				b.expect(t, "the other before the next of the busy name", "other")
			} else {
				b.expect(t, "both names", "busy0", "other")
				b.finish("busy0")
			}
			if r := b.send("busy5", &Peer{}, c, "busy"); c != admission && r != queuedOK {
				t.Errorf("3 waiting: %s", r)
			}
			b.drain(t)
		})
	}
}

// The same location has a line per class: a device does not wait behind an
// unknown address.
func TestQueueLinePerClass(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(defaultLimits(64))
		for i := range 5 {
			b.send(fmt.Sprint("stranger", i), &Peer{}, fresh, "loc")
		}
		if r := b.send("device", &Peer{}, established, "loc"); r != queuedOK {
			t.Fatal(r)
		}
		b.expect(t, "one of each class", "stranger0", "device")
		b.drain(t)
	})
}

// A message that waits behind another one of its peer counts for its name from
// its arrival, but does not take the turn.
func TestQueueNameBehindPeer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(defaultLimits(64))
		p := &Peer{}
		b.send("first", p, fresh, "")
		b.send("behind", p, admission, "ep")
		b.send("direct", &Peer{}, admission, "ep")
		b.expect(t, "the name is free", "first", "direct")
		for i := range 3 {
			if r := b.send(fmt.Sprint("more", i), &Peer{}, admission, "ep"); r != queuedOK {
				t.Fatal(r)
			}
		}
		if r := b.send("x", &Peer{}, admission, "ep"); r != nameFull {
			t.Errorf("4 waiting: %q, want %q", r, nameFull)
		}
		b.finish("first")
		b.expect(t, "the name is taken", "direct")
		b.drain(t)
	})
}

// Each class keeps to its share of workers and places, and established traffic
// always has its own.
func TestQueueShares(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(defaultLimits(10))
		fill := func(c class, n int) (ok int) {
			for i := range n {
				if b.send(fmt.Sprint(c, "-", i, "-", len(b.labels)), &Peer{}, c, "") == queuedOK {
					ok++
				}
			}
			synctest.Wait()
			return ok
		}
		check := func(what string, got, want int) {
			t.Helper()
			if got != want {
				t.Errorf("%s: %d, want %d", what, got, want)
			}
		}
		check("Registers accepted", fill(admission, 3000), 10+2048)
		check("other new traffic accepted", fill(fresh, 5000), 128+2048)
		check("established accepted", fill(established, 9000), 64+4096)
		b.mu.Lock()
		if want := [classes]int{64, 128, 10}; b.peak != want {
			t.Errorf("workers %v, want %v", b.peak, want)
		}
		b.mu.Unlock()
		b.drain(t)
		if b.peak[admission] != 10 || b.peak[established] > 202 {
			t.Errorf("workers %v", b.peak)
		}
	})
}

// Established traffic alone can use every worker.
func TestQueueEstablishedUsesAllWorkers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(defaultLimits(1))
		for i := range 300 {
			b.send(fmt.Sprint(i), &Peer{}, established, "")
		}
		b.drain(t)
		if b.peak[established] != 193 {
			t.Errorf("%d workers, want 193", b.peak[established])
		}
	})
}

// close discards what has not started, and wait returns when the rest is done.
func TestQueueClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(defaultLimits(1))
		b.send("idle", &Peer{}, fresh, "")
		b.send("running", &Peer{}, admission, "a")
		b.send("queued", &Peer{}, admission, "b")
		b.expect(t, "before", "idle", "running")
		b.finish("idle")
		b.close()
		if r := b.send("x", &Peer{}, established, ""); r != isClosed {
			t.Errorf("after close: %q", r)
		}
		done := make(chan struct{})
		go func() { b.wait(); close(done) }()
		time.Sleep(time.Hour)
		select {
		case <-done:
			t.Error("wait returned with a handler running")
		default:
		}
		b.finish("running")
		<-done
		if slices.Contains(b.order, "queued") {
			t.Error("a queued message was handled after close")
		}
	})
}
