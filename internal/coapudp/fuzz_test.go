package coapudp

import (
	"encoding/binary"
	"testing"
	"testing/synctest"
	"time"

	"github.com/plgd-dev/go-coap/v3/message"
	"github.com/plgd-dev/go-coap/v3/message/codes"
)

// FuzzListener sends sequences of datagrams from a few addresses, with time
// passing in between. data is a list of: address and pause, length, datagram.
// No input may panic, stop the listener from answering, make an answer without a
// peer larger than the datagram, or leave the counters wrong.
//
// Fuzz with -fuzzminimizetime=1x: otherwise Go spends nearly all its time on
// making new inputs smaller.
func FuzzListener(f *testing.F) {
	entry := func(head byte, b ...byte) []byte { return append([]byte{head, byte(len(b))}, b...) }
	f.Add(entry(0, 0x40, 1, 0, 1))
	f.Add(append(entry(1, 0x41, 2, 0, 1, 'x', 0xff, 'd'), entry(1, 0x41, 2, 0, 1, 'x', 0xff, 'd')...)) // a Register and its copy
	f.Add(append(entry(2, 0x40, 2, 0, 1, 0xff, 'd'), entry(0xf2, 0x40, 4, 0, 2)...))                   // and a De-register, later
	f.Add(entry(3, 0x43, 69, 0, 1, 'o', 'b', 's'))
	f.Add(entry(0, 0x40, 0, 0, 1))
	f.Add(entry(0, 0x4f, 1, 0, 1))
	f.Add(entry(0, 0x40, 1, 0, 1, 0xd1, 14, 8)) // Block1
	f.Add(entry(0, 0x50, 1, 0, 1, 0x91, 1))     // OSCORE
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 4096 {
			return
		}
		synctest.Test(t, func(t *testing.T) {
			r := newRig(t, func(c *Config) {
				c.MaxUnregistered = 3
				c.memory = [2]int64{2 * idMapsSize, 4 << 10}
			})
			defer r.end()
			for len(data) >= 2 {
				head, n := data[0], min(int(data[1]), len(data)-2)
				b := data[2 : 2+n]
				data = data[2+n:]
				from := at(int(head & 7))
				known := r.peers.get(from) != nil
				before := len(r.sent[from])
				r.receive(nil, b, from)
				synctest.Wait()
				sent := r.sent[from][before:]
				if len(sent) > 1 {
					t.Fatalf("%x: %d answers", b, len(sent))
				}
				if len(sent) == 1 && !known && r.peers.get(from) == nil && len(sent[0]) > len(b) {
					t.Fatalf("%x: answer %x is larger, and there is no peer", b, sent[0])
				}
				for part := range r.memory.used {
					if u := r.memory.used[part].Load(); u > r.cfg.memory[part] {
						t.Fatalf("%d bytes in part %d", u, part)
					}
				}
				time.Sleep(time.Duration(head>>4) * 20 * time.Second)
				r.sweep(int(head)%shardCount, r.tick(time.Now()))
			}
			r.consistent(t)
			time.Sleep(time.Duration(lifetime+1) * tickLength)
			r.sweepAll()
			ping := binary.BigEndian.AppendUint16([]byte{0x40, 0}, 9)
			if out := r.raw(100, ping); len(out) != 4 {
				t.Errorf("ping answered with %x", out)
			}
			if out := r.raw(100, datagram(t, message.Confirmable, codes.GET, 10, "")); out == nil {
				t.Error("a request from a new address gets no answer")
			}
		})
	})
}
