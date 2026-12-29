package postgres_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/store/postgres"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
)

type watermarkStore interface {
	UplinkWatermark(context.Context) (time.Time, time.Time, error)
	AdvanceUplinkWatermark(context.Context, time.Time) error
}
type pendingUplinkStore interface {
	PendingUplink(context.Context, string, string, string, time.Time) (time.Time, error)
	LookupPendingUplink(context.Context, string, string, string, time.Time) (time.Time, bool, error)
	CompletePendingUplink(context.Context, string, string, string, time.Time) error
}

type receiptStores struct {
	watermark any
	pending   any
	close     func() error
}

func TestUplinkReceiptsContract(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "receipts.db")
		receiptContract(t, func() receiptStores {
			db, err := sqlite.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			return receiptStores{db, db.Registrations(), db.Close}
		})
	})
	t.Run("postgres", func(t *testing.T) {
		dsn := testDSN(t)
		receiptContract(t, func() receiptStores {
			db, err := postgres.OpenDB(dsn)
			if err != nil {
				t.Fatal(err)
			}
			return receiptStores{db.Devices(), db.Registrations(), db.Close}
		})
	})
}

func receiptContract(t *testing.T, open func() receiptStores) {
	t.Helper()
	ctx := context.Background()
	s := open()
	w, ok := s.watermark.(watermarkStore)
	if !ok {
		s.close()
		t.Fatal("devices missing watermark contract")
	}
	p, ok := s.pending.(pendingUplinkStore)
	if !ok {
		s.close()
		t.Fatal("registrations missing pending uplink contract")
	}
	at := time.Date(2026, 1, 1, 0, 0, 0, 123, time.UTC)
	start, mark, err := w.UplinkWatermark(ctx)
	if err != nil || !start.IsZero() || !mark.IsZero() {
		t.Fatalf("empty watermark: %v %v %v", start, mark, err)
	}
	for _, when := range []time.Time{at, at.Add(time.Second), at.Add(-time.Second)} {
		if err := w.AdvanceUplinkWatermark(ctx, when); err != nil {
			t.Fatal(err)
		}
	}
	accepted, err := p.PendingUplink(ctx, "tenant-a", "endpoint", "exchange", at)
	if err != nil || !accepted.Equal(at) {
		t.Fatalf("record: %v %v", accepted, err)
	}
	other, err := p.PendingUplink(ctx, "tenant-b", "endpoint", "exchange", at.Add(time.Second))
	if err != nil || !other.Equal(at.Add(time.Second)) {
		t.Fatalf("tenant record: %v %v", other, err)
	}
	if err := s.close(); err != nil {
		t.Fatal(err)
	}
	s = open()
	defer s.close()
	w = s.watermark.(watermarkStore)
	p = s.pending.(pendingUplinkStore)
	start, mark, err = w.UplinkWatermark(ctx)
	if err != nil || !start.Equal(at) || !mark.Equal(at.Add(time.Second)) {
		t.Fatalf("reopened watermark: %v %v %v", start, mark, err)
	}
	got, found, err := p.LookupPendingUplink(ctx, "tenant-a", "endpoint", "exchange", at.Add(246*time.Second))
	if err != nil || !found || !got.Equal(at) {
		t.Fatalf("reopened pending: %v %v %v", got, found, err)
	}
	got, err = p.PendingUplink(ctx, "tenant-a", "endpoint", "exchange", at.Add(246*time.Second))
	if err != nil || !got.Equal(at) {
		t.Fatalf("retry: %v %v", got, err)
	}
	got, found, err = p.LookupPendingUplink(ctx, "tenant-b", "endpoint", "exchange", at)
	if err != nil || !found || !got.Equal(other) {
		t.Fatalf("tenant isolation: %v %v %v", got, found, err)
	}
	if err := p.CompletePendingUplink(ctx, "tenant-a", "endpoint", "exchange", at.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	_, found, err = p.LookupPendingUplink(ctx, "tenant-a", "endpoint", "exchange", at)
	if err != nil || !found {
		t.Fatalf("stale completion: %v %v", found, err)
	}
	if err := p.CompletePendingUplink(ctx, "tenant-a", "endpoint", "exchange", accepted); err != nil {
		t.Fatal(err)
	}
	_, found, err = p.LookupPendingUplink(ctx, "tenant-a", "endpoint", "exchange", at)
	if err != nil || found {
		t.Fatalf("completed: %v %v", found, err)
	}
	_, found, err = p.LookupPendingUplink(ctx, "tenant-b", "endpoint", "exchange", at)
	if err != nil || !found {
		t.Fatalf("other tenant lost: %v %v", found, err)
	}
	_, found, err = p.LookupPendingUplink(ctx, "tenant-b", "endpoint", "exchange", other.Add(247*time.Second))
	if err != nil || found {
		t.Fatalf("expiry: %v %v", found, err)
	}
	renewed, err := p.PendingUplink(ctx, "tenant-b", "endpoint", "exchange", other.Add(247*time.Second))
	if err != nil || !renewed.Equal(other.Add(247*time.Second)) {
		t.Fatalf("renewal: %v %v", renewed, err)
	}
}
