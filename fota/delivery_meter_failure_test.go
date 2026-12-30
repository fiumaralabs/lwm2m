package fota_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/fota"
	"github.com/plgd-dev/go-coap/v3/message/codes"
	"github.com/plgd-dev/go-coap/v3/net/blockwise"
	"github.com/plgd-dev/go-coap/v3/options"
	"github.com/plgd-dev/go-coap/v3/udp"
)

type failingOwners struct{ down atomic.Bool }

func (o *failingOwners) FirmwareOwnerChecked(string) (string, bool, error) {
	if o.down.Load() {
		return "", false, errors.New("database down")
	}
	return "a", true, nil
}

// A block whose owner lookup fails is refused, so the device retries it and
// the retry is metered.
func TestCoAPDeliveryMeterOwnerFailure(t *testing.T) {
	owners := &failingOwners{}
	owners.down.Store(true)
	var metered atomic.Int64
	server := fota.NewFileServer()
	server.SetDeliveryMeter(owners, func(_, _ string, n int64) { metered.Add(n) })
	server.Add("/fw/a", make([]byte, 48))
	addr, err := server.ListenUDP("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Close() })
	cc, err := udp.Dial(addr.String(), options.WithBlockwise(false, blockwise.SZX1024, time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cc.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	get := func() (codes.Code, int) {
		t.Helper()
		res, err := cc.Get(ctx, "/fw/a")
		if err != nil {
			t.Fatal(err)
		}
		body, err := res.ReadBody()
		if err != nil {
			t.Fatal(err)
		}
		return res.Code(), len(body)
	}
	if code, n := get(); code != codes.ServiceUnavailable || n != 0 || metered.Load() != 0 {
		t.Fatalf("failed lookup = %v with %d bytes, metered %d; want 5.03, empty, unmetered", code, n, metered.Load())
	}
	owners.down.Store(false)
	if code, n := get(); code != codes.Content || n != 48 || metered.Load() != 48 {
		t.Fatalf("retry = %v with %d bytes, metered %d; want 2.05 with 48 metered", code, n, metered.Load())
	}
}
