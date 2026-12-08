package storetest

import (
	"sync"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/apiv1"
)

type ReceiptTimeSeries interface {
	apiv1.TimeSeriesStore
	AppendReceipt(tenant, endpoint, path, receipt string, at time.Time, value any) (bool, error)
	PruneTimeSeries(tenant, endpoint string, before time.Time) error
}

// TimeSeriesReceipt verifies deduplication, isolation and retention.
func TimeSeriesReceipt(t *testing.T, s ReceiptTimeSeries) {
	t.Helper()
	at := time.Unix(123, 0).UTC()
	appendPoint := func(tenant, endpoint, path, key string, want bool) {
		t.Helper()
		got, err := s.AppendReceipt(tenant, endpoint, path, key, at, 1)
		if err != nil || got != want {
			t.Fatalf("append %q %q %q %q: duplicate=%v err=%v", tenant, endpoint, path, key, got, err)
		}
	}
	appendPoint("a", "e", "/03/0/1", "key", false)
	appendPoint("a", "e", "/3/0/1", "key", true)
	appendPoint("b", "e", "/3/0/1", "key", false)
	appendPoint("a", "f", "/3/0/1", "key", false)
	appendPoint("a", "e", "/3/0/2", "key", false)
	appendPoint("a", "e", "/3/0/1", "other", false)
	appendPoint("a", "e", "/3/0/1", "", false)
	appendPoint("a", "e", "/3/0/1", "", false)
	points, err := s.Query("a", "e", "/3/0/1", at, at)
	if err != nil || len(points) != 4 {
		t.Fatalf("points: %#v %v", points, err)
	}
	if err := s.PruneTimeSeries("a", "e", at.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	appendPoint("a", "e", "/3/0/1", "key", false)
	var wg sync.WaitGroup
	results := make(chan bool, 16)
	errs := make(chan error, 16)
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			dup, err := s.AppendReceipt("a", "e", "/3/0/1", "concurrent", at, 1)
			results <- dup
			errs <- err
		}()
	}
	wg.Wait()
	close(results)
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	duplicates := 0
	for dup := range results {
		if dup {
			duplicates++
		}
	}
	if duplicates != 15 {
		t.Fatalf("concurrent duplicates = %d, want 15", duplicates)
	}
}
