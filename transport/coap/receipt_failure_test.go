package coap_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/testclient"
	"github.com/fiumaralabs/lwm2m/transport/coap"
)

func TestNotifyFailureDoesNotCacheACK(t *testing.T) {
	var attempts atomic.Int32
	srv := server.New(server.Config{OnNotificationPersist: func(server.Notification) error {
		if attempts.Add(1) == 1 {
			return errors.New("injected persistence failure")
		}
		return nil
	}})
	defer srv.Close()
	b := coap.New(srv)
	defer b.Close()
	addr, err := b.ListenUDP("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	c := testclient.New(testclient.Config{Endpoint: "e", DisableBlockwise: true})
	defer c.Close()
	p := lwm2m.MustParsePath("/3/0/0")
	c.Set(p, lwm2m.String("value"))
	if err := c.Dial(addr.String()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := c.Register(ctx); err != nil {
		t.Fatal(err)
	}
	if _, _, err := srv.Observe(ctx, "e", p, server.ObserveOptions{}); err != nil {
		t.Fatal(err)
	}
	req, _ := c.LastRequest()
	failed, stop := context.WithTimeout(ctx, 200*time.Millisecond)
	result, err := c.NotifyRawMID(failed, req.Token, 1, 42000, lwm2m.FormatText, []byte("retry"))
	stop()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("failed notification got response %v, error %v; want no ACK or RST", result, err)
	}
	result, err = c.NotifyRawMID(ctx, req.Token, 1, 42000, lwm2m.FormatText, []byte("retry"))
	if err != nil || result != testclient.NotifyAcked {
		t.Fatalf("retry: result=%v err=%v", result, err)
	}
	if got := attempts.Load(); got != 2 {
		t.Fatalf("persistence attempts=%d, want 2; ACK may have been cached", got)
	}
}
