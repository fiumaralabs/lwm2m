package oscore_test

import (
	"sync"
	"testing"

	"github.com/fiumaralabs/lwm2m/security/oscore"
	"github.com/fiumaralabs/lwm2m/store/memory"
	"github.com/plgd-dev/go-coap/v3/message"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

func TestConcurrentContextsReserveUniquePIVs(t *testing.T) {
	s := &memory.OSCORESequences{}
	p := oscore.Params{MasterSecret: []byte("0123456789abcdef"), SenderID: []byte{1}, RecipientID: []byte{2}, SequenceStore: s, SequenceReservation: 3}
	var contexts []*oscore.Context
	for range 8 {
		c, err := oscore.New(p)
		if err != nil {
			t.Fatal(err)
		}
		contexts = append(contexts, c)
	}
	values := make(chan uint64, 800)
	var wg sync.WaitGroup
	for _, c := range contexts {
		for range 4 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for range 25 {
					_, x, err := c.ProtectRequest(message.Message{Code: codes.GET})
					if err != nil {
						t.Error(err)
						return
					}
					values <- x.RequestPIV()
				}
			}()
		}
	}
	wg.Wait()
	close(values)
	seen := map[uint64]bool{}
	for n := range values {
		if seen[n] {
			t.Errorf("reused PIV %d", n)
		}
		seen[n] = true
	}
	if len(seen) != 800 {
		t.Fatalf("got %d unique PIVs", len(seen))
	}
}
