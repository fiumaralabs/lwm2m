package sqlite

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/fiumaralabs/lwm2m/store/memory"
)

type pendingStore interface {
	PendingUplink(context.Context, string, string, string, time.Time) (time.Time, error)
	LookupPendingUplink(context.Context, string, string, string, time.Time) (time.Time, bool, error)
	CompletePendingUplink(context.Context, string, string, string, time.Time) error
}

func TestPendingUplinkSharedContract(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for name, raw := range map[string]any{"memory": &memory.Devices{}, "sqlite": db.Registrations()} {
		t.Run(name, func(t *testing.T) {
			s, ok := raw.(pendingStore)
			if !ok {
				t.Fatal("store does not implement pending receipt contract")
			}
			ctx := context.Background()
			at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			first, err := s.PendingUplink(ctx, "t", "e", "x", at)
			if err != nil || !first.Equal(at) {
				t.Fatalf("first: %v %v", first, err)
			}
			got, found, err := s.LookupPendingUplink(ctx, "t", "e", "x", at.Add(246*time.Second))
			if err != nil || !found || !got.Equal(at) {
				t.Fatalf("pending after failure: %v %v %v", got, found, err)
			}
			got, err = s.PendingUplink(ctx, "t", "e", "x", at.Add(246*time.Second))
			if err != nil || !got.Equal(at) {
				t.Fatalf("retry: %v %v", got, err)
			}
			_, found, err = s.LookupPendingUplink(ctx, "other", "e", "x", at)
			if err != nil || found {
				t.Fatalf("isolation: %v %v", found, err)
			}
			got, err = s.PendingUplink(ctx, "t", "e", "x", at.Add(247*time.Second))
			if err != nil || !got.Equal(at.Add(247*time.Second)) {
				t.Fatalf("reuse: %v %v", got, err)
			}
			if err = s.CompletePendingUplink(ctx, "t", "e", "x", first); err != nil {
				t.Fatal(err)
			}
			_, found, err = s.LookupPendingUplink(ctx, "t", "e", "x", at.Add(247*time.Second))
			if err != nil || !found {
				t.Fatalf("stale completion: %v %v", found, err)
			}
			if err = s.CompletePendingUplink(ctx, "t", "e", "x", got); err != nil {
				t.Fatal(err)
			}
			_, found, err = s.LookupPendingUplink(ctx, "t", "e", "x", at.Add(247*time.Second))
			if err != nil || found {
				t.Fatalf("completion: %v %v", found, err)
			}
		})
	}
}

func TestPendingUplinkPrunesExpiredRows(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	_, err = db.Registrations().PendingUplink(ctx, "t", "old", "x", at)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Registrations().PendingUplink(ctx, "t", "new", "x", at.Add(247*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	var count int
	if err = db.db.QueryRow(`SELECT COUNT(*) FROM notify_pending_receipts`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("expired rows retained: count=%d, want 1", count)
	}
}
