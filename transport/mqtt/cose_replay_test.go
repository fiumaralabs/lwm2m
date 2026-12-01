package mqtt

import (
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

func replayMessage(t *testing.T, token uint64) []byte {
	t.Helper()
	data, err := seal(testKey, &Message{Token: token, Operation: u64(OpUpdate)})
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestCOSEReplayBroker(t *testing.T) {
	e := newEnv(t, "", func(c *Config) { c.COSE = func(string) *COSEKey { return testKey } })
	c := newRawClient(t, e.addr, e.b.Topic(ep))
	data := c.sealed(&Message{Operation: u64(OpRegister), Token: 1, Lifetime: u64(60), Version: str("1.2"), Payload: []byte("</3/0>")})
	c.send(data)
	if r, _ := c.next(testKey, 3*time.Second, resultFor(1)); r == nil || *r.Result != 201 {
		t.Fatalf("register response: %+v", r)
	}
	c.send(data)
	if r, _ := c.next(testKey, 500*time.Millisecond, resultFor(1)); r != nil {
		t.Fatalf("replay answered: %+v", r)
	}
}

func TestCOSEReplayRejected(t *testing.T) {
	b := &Binding{}
	data := replayMessage(t, 1)
	if _, err := b.unwrapInbound("peer", data, testKey); err != nil {
		t.Fatal(err)
	}
	if _, err := b.unwrapInbound("peer", data, testKey); !errors.Is(err, errReplay) {
		t.Fatalf("replay error = %v", err)
	}
}

func TestCOSEReplayAgesOut(t *testing.T) {
	size := 2
	b := &Binding{cfg: Config{COSEReplayWindow: &size}}
	first := replayMessage(t, 1)
	for _, data := range [][]byte{first, replayMessage(t, 2), replayMessage(t, 3), first} {
		if _, err := b.unwrapInbound("peer", data, testKey); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCOSEReplayPeerIsolation(t *testing.T) {
	b := &Binding{}
	data := replayMessage(t, 1)
	for _, peer := range []string{"first", "second"} {
		if _, err := b.unwrapInbound(peer, data, testKey); err != nil {
			t.Fatal(err)
		}
		if _, err := b.unwrapInbound(peer, data, testKey); !errors.Is(err, errReplay) {
			t.Fatalf("%s replay: %v", peer, err)
		}
	}
}

func TestCOSEReplayDisabled(t *testing.T) {
	size := 0
	b := &Binding{cfg: Config{COSEReplayWindow: &size}}
	data := replayMessage(t, 1)
	for i := 0; i < 2; i++ {
		if _, err := b.unwrapInbound("peer", data, testKey); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCOSEReplayConcurrent(t *testing.T) {
	b := &Binding{}
	data := replayMessage(t, 1)
	var wg sync.WaitGroup
	errs := make(chan error, 32)
	for i := 0; i < cap(errs); i++ {
		wg.Add(1)
		go func() { defer wg.Done(); _, err := b.unwrapInbound("peer", data, testKey); errs <- err }()
	}
	wg.Wait()
	close(errs)
	accepted, rejected := 0, 0
	for err := range errs {
		if err == nil {
			accepted++
		} else if errors.Is(err, errReplay) {
			rejected++
		} else {
			t.Fatal(err)
		}
	}
	if accepted != 1 || rejected != 31 {
		t.Fatalf("accepted %d rejected %d", accepted, rejected)
	}
}

func TestCOSEReplayPeerEviction(t *testing.T) {
	b := &Binding{}
	data := replayMessage(t, 1)
	for i := 0; i < 257; i++ {
		if _, err := b.unwrapInbound(fmt.Sprint(i), data, testKey); err != nil {
			t.Fatal(err)
		}
	}
	if len(b.replay.peers) != 256 {
		t.Fatalf("peer count: %d", len(b.replay.peers))
	}
	if _, err := b.unwrapInbound("0", data, testKey); err != nil {
		t.Fatalf("evicted peer: %v", err)
	}
}

func TestCOSEReplayInvalidDoesNotPoison(t *testing.T) {
	b := &Binding{}
	data := replayMessage(t, 1)
	wrong := *testKey
	wrong.Key = []byte("fedcba9876543210")
	if _, err := b.unwrapInbound("peer", data, &wrong); err == nil {
		t.Fatal("invalid key accepted")
	}
	if _, err := b.unwrapInbound("peer", data, testKey); err != nil {
		t.Fatal(err)
	}
}
