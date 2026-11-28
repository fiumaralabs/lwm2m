package oscore

import (
	"errors"
	"sync"
	"testing"
)

type testSequenceStore struct {
	mu   sync.Mutex
	high uint64
	fail bool
}

func (s *testSequenceStore) ReserveSequence(_ [32]byte, count uint64) (uint64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fail {
		return 0, errors.New("storage unavailable")
	}
	start := s.high
	s.high += count
	return start, nil
}

func TestSequenceRestart(t *testing.T) {
	s := &testSequenceStore{}
	p := Params{MasterSecret: []byte("0123456789abcdef"), SenderID: []byte{1}, RecipientID: []byte{2}, SequenceStore: s, SequenceReservation: 8}
	a, err := New(p)
	if err != nil {
		t.Fatal(err)
	}
	first, err := a.nextPIV()
	if err != nil {
		t.Fatal(err)
	}
	b, err := New(p)
	if err != nil {
		t.Fatal(err)
	}
	if b.Sequence() != 8 {
		t.Fatalf("restored sequence %d", b.Sequence())
	}
	next, err := b.nextPIV()
	if err != nil {
		t.Fatal(err)
	}
	if string(first) == string(next) || len(next) != 1 || next[0] != 8 {
		t.Fatalf("first %x, after restart %x", first, next)
	}
	b.SetSequence(0)
	next, err = b.nextPIV()
	if err != nil || next[0] != 9 {
		t.Fatalf("set sequence rewound reservation: %x %v", next, err)
	}
	s.fail = true
	if _, err := New(p); err == nil {
		t.Fatal("storage failure must fail closed")
	}
	for i := 0; i < 6; i++ {
		if _, err := b.nextPIV(); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := b.nextPIV(); err == nil {
		t.Fatal("failed renewal must not emit a PIV")
	}
}
