//go:build unix

package coap

import (
	"runtime"
	"syscall"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/server"
	"github.com/plgd-dev/go-coap/v3/message"
	"github.com/plgd-dev/go-coap/v3/message/codes"
	"github.com/plgd-dev/go-coap/v3/net/blockwise"
)

func cpuTime(t *testing.T) time.Duration {
	var u syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &u); err != nil {
		t.Fatal(err)
	}
	return time.Duration(u.Utime.Nano() + u.Stime.Nano())
}

// A NoSec device that sends 5,000 large notifications and answers no Block2
// request costs a few goroutines and no CPU, and its newest value still
// arrives. Not parallel: it measures the process.
func TestLargeNotificationFlood(t *testing.T) {
	h := newHarness(t, func(c *server.Config) { c.RequestTimeout = 93 * time.Second }) // the default
	d := h.rawPeer(t, "raw", false)
	d.register("raw")
	ob, tok := d.observe(h, "/3/0/0", 1)
	before := runtime.NumGoroutine()

	const n = 5000
	body := largeBody("A")
	for i := range n {
		d.mid++
		d.send(message.Message{Type: message.NonConfirmable, Code: codes.Content, MessageID: d.mid, Token: tok,
			Options: message.Options{uintOption(message.Observe, uint32(2+i)), uintOption(message.ContentFormat, 0), blockOption(message.Block2, blockwise.SZX512, 0, true)}, Payload: []byte(body[:512])})
		if i%10 == 9 { // wait for the server, whose queue holds 16
			d.send(message.Message{Type: message.Confirmable, Code: codes.Empty, MessageID: 60000 + int32(i/10)})
			for m := d.mustRecv("ping reply"); m.Type != message.Reset; m = d.mustRecv("ping reply") {
			}
		}
	}
	time.Sleep(100 * time.Millisecond)
	goroutines := runtime.NumGoroutine() - before
	const window = 2 * time.Second
	cpu := cpuTime(t)
	time.Sleep(window)
	load := float64(cpuTime(t)-cpu) / float64(window)
	t.Logf("%d notifications: %d more goroutines, %.1f%% of a core", n, goroutines, 100*load)
	if goroutines > maxTransferGoroutines {
		t.Errorf("%d more goroutines, want at most %d", goroutines, maxTransferGoroutines)
	}
	if load > 0.1 {
		t.Errorf("%.0f%% of a core while idle, want at most 10%%", 100*load)
	}
	if t.Failed() {
		return
	}
	d.serve(body, false)
	h.wantDelivered(ob, body)
}
