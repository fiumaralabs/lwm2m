package oscore_test

import (
	"github.com/fiumaralabs/lwm2m/security/oscore"
	"github.com/fiumaralabs/lwm2m/store/memory"
	"testing"
)

func TestSequenceEmptySenderIDNormalization(t *testing.T) {
	s := &memory.OSCORESequences{}
	p := oscore.Params{MasterSecret: []byte("0123456789abcdef"), SenderID: nil, RecipientID: []byte{1}, SequenceStore: s, SequenceReservation: 2}
	a, err := oscore.New(p)
	if err != nil {
		t.Fatal(err)
	}
	p.SenderID = []byte{}
	b, err := oscore.New(p)
	if err != nil {
		t.Fatal(err)
	}
	if a.Sequence() == b.Sequence() {
		t.Fatalf("equivalent empty sender IDs allocated sequence %d twice", a.Sequence())
	}
}
