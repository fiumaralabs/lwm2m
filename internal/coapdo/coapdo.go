// Package coapdo sends CoAP requests with the retransmission timing of
// RFC 7252 §4.2.
package coapdo

import (
	"time"

	"github.com/plgd-dev/go-coap/v3/message/pool"
	"github.com/plgd-dev/go-coap/v3/mux"
	"github.com/plgd-dev/go-coap/v3/udp/client"
)

// tick is how late a retransmission can be.
const tick = 100 * time.Millisecond

// Do is cc.Do with retransmissions on time. go-coap (v3.10.0) computes the
// timeouts of RFC 7252 §4.2 but looks for expired ones every 4 s only. A
// shorter options.WithPeriodicRunner would visit every idle peer as often;
// this checks only connections with a request in flight.
func Do(cc mux.Conn, m *pool.Message) (*pool.Message, error) {
	if uc, ok := cc.(*client.Conn); ok {
		deadline, bounded := m.Context().Deadline()
		done := make(chan struct{})
		defer close(done)
		go func() {
			t := time.NewTicker(tick)
			defer t.Stop()
			for {
				select {
				case <-done:
					return
				case <-uc.Context().Done():
					return
				case now := <-t.C:
					if bounded && !now.Before(deadline) {
						return // cc.Do ends with the context's own error
					}
					uc.CheckExpirations(now)
				}
			}
		}()
	}
	return cc.Do(m)
}
