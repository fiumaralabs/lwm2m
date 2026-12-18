package coap

import (
	"testing"
	"time"
)

func TestHarnessAllowsHandshakeUnderLoad(t *testing.T) {
	h := newHarness(t)
	deadline, ok := h.ctx.Deadline()
	if !ok || time.Until(deadline) < 50*time.Second {
		t.Fatalf("test client context should allow at least 50 seconds for a handshake, deadline %v", deadline)
	}
}
