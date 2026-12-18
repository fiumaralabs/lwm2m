package testclient

import (
	"context"
	"testing"
	"time"
)

func TestHandshakeContextDeadlineAndCancellation(t *testing.T) {
	parent, stop := context.WithCancel(context.Background())
	ctx, cancel := HandshakeContext(parent)
	defer cancel()
	deadline, ok := ctx.Deadline()
	if !ok || time.Until(deadline) < 50*time.Second || time.Until(deadline) > 60*time.Second {
		t.Fatalf("unexpected handshake deadline: %v", deadline)
	}
	stop()
	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
		t.Fatal("parent cancellation did not cancel handshake context")
	}
}
