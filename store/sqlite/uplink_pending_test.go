package sqlite

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestPendingUplinkRestartExpiryAndIsolation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	ctx := context.Background()
	at := time.Now().UTC().Truncate(time.Nanosecond)
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	first, err := db.Registrations().PendingUplink(ctx, "a", "one", "x", at)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, c := range []struct {
		tenant, endpoint, exchange string
		at, want                   time.Time
	}{
		{"a", "one", "x", at.Add(246 * time.Second), first},
		{"b", "one", "x", at.Add(time.Second), at.Add(time.Second)},
		{"a", "two", "x", at.Add(time.Second), at.Add(time.Second)},
		{"a", "one", "y", at.Add(time.Second), at.Add(time.Second)},
		{"a", "one", "x", at.Add(247 * time.Second), at.Add(247 * time.Second)},
	} {
		got, err := db.Registrations().PendingUplink(ctx, c.tenant, c.endpoint, c.exchange, c.at)
		if err != nil || !got.Equal(c.want) {
			t.Fatalf("%+v: got %v, %v", c, got, err)
		}
	}
	if err := db.Registrations().CompletePendingUplink(ctx, "a", "one", "x", first); err != nil {
		t.Fatal(err)
	}
	got, err := db.Registrations().PendingUplink(ctx, "a", "one", "x", at.Add(248*time.Second))
	if err != nil || !got.Equal(at.Add(247*time.Second)) {
		t.Fatalf("stale completion removed newer record: %v %v", got, err)
	}
}
