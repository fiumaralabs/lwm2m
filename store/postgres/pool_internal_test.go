package postgres

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"
)

func limitedPool(t *testing.T, timeout time.Duration) *pool {
	t.Helper()
	dsn := os.Getenv("LWM2M_POSTGRES_TEST_DSN")
	if dsn == "" {
		t.Skip("LWM2M_POSTGRES_TEST_DSN is unset")
	}
	p := openPool(dsn)
	p.timeout = timeout
	p.db.SetMaxOpenConns(1) // A call that keeps its connection blocks the next.
	t.Cleanup(func() { p.Close() })
	return p
}

func TestDefaultCallTimeout(t *testing.T) {
	p := openPool("postgres://127.0.0.1:1/unused") // Does not connect.
	defer p.Close()
	if p.timeout != 10*time.Second {
		t.Errorf("default limit = %v, want the documented 10 s", p.timeout)
	}
}

// The limit is for one step, so long work that makes progress is not cut off.
func TestPoolLimitAllowsProgress(t *testing.T) {
	p := limitedPool(t, time.Second)
	tx, err := p.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for range 4 {
		if _, err := tx.Exec(`SELECT pg_sleep(0.4)`); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	// Rows larger than the server's send buffer arrive one by one.
	rows, err := p.Query(`SELECT pg_sleep(0.4), repeat('x', 100000) FROM generate_series(1,4)`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		n++
	}
	if err := rows.Err(); err != nil || n != 4 {
		t.Fatalf("%d rows, %v; want 4", n, err)
	}
}

func TestPoolLimitEndsCalls(t *testing.T) {
	p := limitedPool(t, 300*time.Millisecond)
	const slow = `SELECT 1 FROM pg_sleep(20)`
	var n int
	calls := map[string]func(context.Context) error{
		"Exec":     func(ctx context.Context) error { _, err := p.ExecContext(ctx, slow); return err },
		"Query":    func(ctx context.Context) error { _, err := p.QueryContext(ctx, slow); return err },
		"QueryRow": func(ctx context.Context) error { return p.QueryRowContext(ctx, slow).Scan(&n) },
		"Tx": func(ctx context.Context) error {
			tx, err := p.BeginTx(ctx, nil)
			if err != nil {
				return err
			}
			defer tx.Rollback()
			return tx.QueryRowContext(ctx, slow).Scan(&n)
		},
		"Detached": func(ctx context.Context) error {
			tx, err := p.beginDetached(ctx)
			if err != nil {
				return err
			}
			defer tx.Rollback()
			_, err = tx.ExecContext(ctx, slow)
			return err
		},
	}
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			start := time.Now()
			if err := call(context.Background()); !errors.Is(err, errCallTimeout) {
				t.Errorf("slow call: %v, want the call timeout", err)
			}
			// The caller's own context still ends the call, and is not reported
			// as a timeout.
			ctx, cancel := context.WithCancel(context.Background())
			time.AfterFunc(100*time.Millisecond, cancel)
			if err := call(ctx); err == nil || errors.Is(err, errCallTimeout) {
				t.Errorf("cancelled call: %v, want a cancellation", err)
			}
			if d := time.Since(start); d > 5*time.Second {
				t.Errorf("calls took %v", d)
			}
			if err := p.QueryRow(`SELECT 1`).Scan(&n); err != nil {
				t.Errorf("next call: %v", err)
			}
		})
	}

	// Waiting for a connection counts too.
	tx, err := p.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Exec(`SELECT 1`); !errors.Is(err, errCallTimeout) {
		t.Errorf("call without a free connection: %v, want the call timeout", err)
	}
	if err := tx.Commit(); err != nil {
		t.Errorf("idle transaction: %v", err)
	}
}

func TestDetachedTransactionOutlivesRequest(t *testing.T) {
	p := limitedPool(t, time.Second)
	ctx, cancel := context.WithCancel(context.Background())
	tx, err := p.beginDetached(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	cancel()
	if _, err := tx.Exec(`SELECT 1`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func TestServerKeepAlive(t *testing.T) {
	p := limitedPool(t, time.Second)
	var idle string
	if err := p.QueryRow(`SHOW tcp_keepalives_idle`).Scan(&idle); err != nil || idle != "15" {
		t.Errorf("tcp_keepalives_idle = %q, %v; want 15", idle, err)
	}
}

func TestDeleteInBatches(t *testing.T) {
	p := limitedPool(t, 10*time.Second)
	tx, err := p.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`CREATE TEMP TABLE batch_test ON COMMIT DROP AS SELECT generate_series(1,$1::int) n`, 2*deleteBatch+10); err != nil {
		t.Fatal(err)
	}
	n, err := deleteInBatches(context.Background(), tx, `DELETE FROM batch_test WHERE ctid = ANY(ARRAY(SELECT ctid FROM batch_test WHERE n>$1 LIMIT $2))`, 5)
	if err != nil || n != 2*deleteBatch+5 {
		t.Errorf("deleted %d, %v; want %d", n, err, 2*deleteBatch+5)
	}
	var left int
	if err := tx.QueryRow(`SELECT count(*) FROM batch_test`).Scan(&left); err != nil || left != 5 {
		t.Errorf("%d rows left, %v; want 5", left, err)
	}
}

// During a shutdown the first call that gets no answer in time ends the others,
// also the ones that wait for something else than PostgreSQL. Before that, calls
// work as usual.
func TestPoolShutdown(t *testing.T) {
	const timeout = 500 * time.Millisecond
	p := limitedPool(t, timeout)
	p.db.SetMaxOpenConns(4)
	slow := func() error { _, err := p.Exec(`SELECT pg_sleep(20)`); return err }
	if err := slow(); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("slow call = %v", err)
	}
	p.end.begun.Store(true)
	// The timeout before the shutdown does not count.
	if _, err := p.Exec(`SELECT pg_sleep(0.1)`); err != nil {
		t.Fatalf("call during the shutdown: %v", err)
	}
	tx, err := p.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	regs := &Registrations{db: p, mu: make(chan struct{}, 1)}
	regs.mu <- struct{}{}
	locked := make(chan time.Duration, 1)
	start := time.Now()
	if err := slow(); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("slow call = %v", err)
	}
	if took := time.Since(start); took < timeout/2 {
		t.Errorf("the first slow call failed after %v, want the limit of %v", took, timeout)
	}
	start = time.Now()
	go func() { _ = regs.lock(); locked <- time.Since(start) }()
	for name, call := range map[string]func() error{
		"call":         slow,
		"transaction":  func() error { _, err := tx.Exec(`SELECT 1`); return err },
		"begin":        func() error { _, err := p.Begin(); return err },
		"with content": func() error { _, err := p.withTransfer(5 << 20).Exec(`SELECT pg_sleep(20)`); return err },
	} {
		if err := call(); err == nil {
			t.Errorf("%s after the first timeout succeeded", name)
		}
	}
	if took := time.Since(start); took > timeout/2 {
		t.Errorf("calls after the first timeout took %v", took)
	}
	if took := <-locked; took > timeout/2 {
		t.Errorf("the wait for the registration lock took %v", took)
	}
}
