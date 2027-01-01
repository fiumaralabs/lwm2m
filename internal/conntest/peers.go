package conntest

import (
	"net"
	"testing"
	"time"
)

// PeerLimit fails t unless the plain UDP listener at addr, which is set to keep
// a few peers, answers requests from many addresses, though it may drop some
// until a peer has been idle long enough. It returns how many were dropped at
// first.
func PeerLimit(t *testing.T, addr string, n int) (dropped int) {
	t.Helper()
	get := []byte{0x40, 1, 0x12, 0x34, 0xb1, 'x'} // CON GET /x
	for i := range n {
		c, err := net.Dial("udp", addr)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close() // open until the end, so that no address is used twice
		for try := 0; ; try++ {
			if _, err := c.Write(get); err != nil {
				t.Fatal(err)
			}
			_ = c.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
			if _, err := c.Read(make([]byte, 100)); err == nil {
				break
			} else if try == 10 {
				t.Fatalf("address %d gets no answer: %v", i+1, err)
			}
			if try == 0 {
				dropped++
			}
		}
	}
	return dropped
}
