package admission

import (
	"context"
	"testing"
	"time"
)

func TestReceiptClock(t *testing.T) {
	now := time.Unix(42, 0)
	ctx := WithReceiptClock(context.Background(), func() time.Time { return now })
	if got := ReceiptClock(ctx)(); !got.Equal(now) {
		t.Fatalf("got %v", got)
	}
}
