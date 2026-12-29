package storetest

import (
	"sync"
	"testing"

	"github.com/fiumaralabs/lwm2m/transport/sms"
)

// SMSCounters checks durable counter behavior. open must open the same database on each call.
func SMSCounters(t *testing.T, open func(*testing.T) (sms.CounterStore, func() error)) {
	t.Helper()
	s, closeStore := open(t)
	last, err := s.LastSMSCounter("unknown")
	if err != nil || last != 0 {
		t.Fatalf("unknown: %d %v", last, err)
	}
	for _, want := range []uint64{5, 6, 9} {
		got, err := s.NextSMSCounter("one", want, 9)
		if err != nil || got != want {
			t.Fatalf("next: got %d want %d: %v", got, want, err)
		}
	}
	if _, err := s.NextSMSCounter("one", 1, 9); err == nil {
		t.Fatal("exhaustion accepted")
	}
	if got, err := s.NextSMSCounter("two", 0, 9); err != nil || got != 1 {
		t.Fatalf("isolated: %d %v", got, err)
	}
	for _, tc := range []struct {
		n    uint64
		want bool
	}{{0, false}, {7, true}, {7, false}, {6, false}, {8, true}} {
		got, err := s.AcceptSMSCounter("one", tc.n)
		if err != nil || got != tc.want {
			t.Fatalf("accept %d: %v %v", tc.n, got, err)
		}
	}
	if got, err := s.AcceptSMSCounter("two", 7); err != nil || !got {
		t.Fatalf("isolated receive: %v %v", got, err)
	}
	if err := closeStore(); err != nil {
		t.Fatal(err)
	}
	s, closeStore = open(t)
	defer closeStore()
	if got, err := s.LastSMSCounter("one"); err != nil || got != 9 {
		t.Fatalf("reopen last: %d %v", got, err)
	}
	if got, err := s.NextSMSCounter("one", 1, 10); err != nil || got != 10 {
		t.Fatalf("reopen next: %d %v", got, err)
	}
	if got, err := s.AcceptSMSCounter("one", 8); err != nil || got {
		t.Fatalf("reopen replay: %v %v", got, err)
	}
	const count = 32
	values := make(chan uint64, count)
	errs := make(chan error, count)
	var wg sync.WaitGroup
	for range count {
		wg.Add(1)
		go func() {
			defer wg.Done()
			n, err := s.NextSMSCounter("concurrent", 1, count)
			if err != nil {
				errs <- err
				return
			}
			values <- n
		}()
	}
	wg.Wait()
	close(values)
	close(errs)
	for err := range errs {
		t.Errorf("concurrent: %v", err)
	}
	seen := map[uint64]bool{}
	for n := range values {
		if n < 1 || n > count || seen[n] {
			t.Errorf("duplicate or out of range: %d", n)
		}
		seen[n] = true
	}
	if len(seen) != count {
		t.Errorf("got %d distinct counters, want %d", len(seen), count)
	}
}
