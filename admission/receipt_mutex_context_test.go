package admission

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestSQLiteReceiptOperationsCancelWhileMutexLocked(t *testing.T) {
	s, err := OpenSQLiteBindingStore(filepath.Join(t.TempDir(), "admission.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	cases := map[string]func(context.Context) error{
		"admitted": func(ctx context.Context) error {
			return s.CommitAdmitted(ctx, Binding{DecisionDigest: "d"}, Receipt{DecisionDigest: "d", ExpiresAt: time.Now().Add(time.Hour)}, func(*sql.Tx) error { return nil })
		},
		"existing": func(ctx context.Context) error {
			return s.CommitExisting(ctx, "e", "t", "i", "f", "d", func(*sql.Tx) error { return nil })
		},
		"prune": func(ctx context.Context) error { return s.Prune(ctx, time.Now()) },
	}
	for name, call := range cases {
		t.Run(name, func(t *testing.T) {
			s.mu.Lock()
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan error, 1)
			go func() { done <- call(ctx) }()
			cancel()
			select {
			case err := <-done:
				if !errors.Is(err, context.Canceled) {
					t.Errorf("got %v, want context cancellation", err)
				}
				s.mu.Unlock()
			case <-time.After(750 * time.Millisecond):
				t.Error("receipt operation waited for mutex after cancellation")
				s.mu.Unlock()
				<-done
			}
		})
	}
}
