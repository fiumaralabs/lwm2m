package postgres

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"net"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
)

// DefaultCallTimeout is the time limit of a pool opened with OpenDB; see
// DB.SetCallTimeout.
const DefaultCallTimeout = 10 * time.Second

var errCallTimeout = fmt.Errorf("postgres: no answer within the call timeout: %w", context.DeadlineExceeded)

// pool is a sql.DB whose calls all have a time limit. Without one, a call on a
// connection that died silently never returns and keeps its place in the pool.
// It deliberately has no method that gives access to the sql.DB itself.
//
// The limit covers one step: the wait for a connection together with the first
// answer, each further statement of a transaction, or each further row. Work
// that makes progress may take longer, such as starting a job on many devices.
type pool struct {
	db      *sql.DB
	timeout time.Duration
	end     *shutdown
}

// shutdown makes calls fail without waiting once one of them reached its limit
// after begun was set. Otherwise a shutdown takes the limit for each call that
// it makes, or waits for, one after the other.
type shutdown struct {
	begun  atomic.Bool
	failed context.Context // ends at that first timeout
	fail   context.CancelFunc
}

func newShutdown() *shutdown {
	s := &shutdown{}
	s.failed, s.fail = context.WithCancel(context.Background())
	return s
}

// timedOut notes that a call reached its limit.
func (s *shutdown) timedOut() {
	if s.begun.Load() {
		s.fail()
	}
}

func openPool(dsn string) *pool {
	p := &pool{timeout: DefaultCallTimeout, end: newShutdown()}
	p.db = sql.OpenDB(&connector{dsn: dsn, pool: p})
	return p
}

// connector opens connections that notice a dead peer.
type connector struct {
	dsn  string
	pool *pool
}

func (c *connector) Driver() driver.Driver { return stdlib.GetDefaultDriver() }

// Connect has its own limit: database/sql also calls it without a deadline.
func (c *connector) Connect(ctx context.Context) (driver.Conn, error) {
	ctx, cancel := context.WithTimeoutCause(ctx, c.pool.timeout, errCallTimeout)
	defer cancel()
	config, err := pgx.ParseConfig(c.dsn) // Each time, so a changed password file is read.
	if err != nil {
		return nil, err
	}
	if n := len(config.Fallbacks); n > 0 && config.ConnectTimeout == 0 {
		// A host that does not answer must leave time for the next one.
		config.ConnectTimeout = c.pool.timeout / time.Duration(n+1)
	}
	// Both ends give up an idle connection about 30 s after the other is lost.
	config.DialFunc = (&net.Dialer{
		Timeout:         config.ConnectTimeout,
		KeepAliveConfig: net.KeepAliveConfig{Enable: true, Idle: 15 * time.Second, Interval: 5 * time.Second, Count: 3},
	}).DialContext
	return stdlib.GetConnector(*config, stdlib.OptionShouldPing(c.shouldPing), stdlib.OptionAfterConnect(serverKeepAlive)).Connect(ctx)
}

// serverKeepAlive makes PostgreSQL end the session of a lost connection. Its
// default is often two hours, in which an open transaction keeps its locks. These
// are not startup parameters, because PgBouncer refuses those.
func serverKeepAlive(ctx context.Context, conn *pgx.Conn) error {
	_, err := conn.PgConn().Exec(ctx, `SET tcp_keepalives_idle=15; SET tcp_keepalives_interval=5; SET tcp_keepalives_count=3`).ReadAll()
	var refused *pgconn.PgError
	if errors.As(err, &refused) {
		return nil // A compatible server without these settings.
	}
	return err
}

// shouldPing checks a connection that was idle before it is used again. It
// takes a fraction of the limit, so that a call that finds dead connections
// still has time to open a new one. A failed ping closes the connection; pgx
// then pings again, which fails at once, and database/sql discards it.
func (c *connector) shouldPing(ctx context.Context, p stdlib.ShouldPingParams) bool {
	if p.IdleDuration <= time.Second {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, c.pool.timeout/5)
	defer cancel()
	return p.Conn.PgConn().Ping(ctx) != nil
}

// limit cancels ctx when a step takes too long.
type limit struct {
	ctx     context.Context
	cancel  context.CancelCauseFunc
	timer   *time.Timer
	timeout time.Duration
	pool    *shutdown
	release func() bool // from pool
}

func newLimit(ctx context.Context, timeout time.Duration, pool *shutdown) *limit {
	ctx, cancel := context.WithCancelCause(ctx)
	timer := time.AfterFunc(timeout, func() { cancel(errCallTimeout); pool.timedOut() })
	return &limit{ctx, cancel, timer, timeout, pool, context.AfterFunc(pool.failed, func() { cancel(errCallTimeout) })}
}

func (l *limit) end() {
	l.timer.Stop()
	l.release()
	l.cancel(nil)
}

// err makes a call that reached the limit report that, not a cancellation.
func (l *limit) err(err error) error {
	if err == nil || context.Cause(l.ctx) != errCallTimeout {
		return err
	}
	return fmt.Errorf("%w (%v)", errCallTimeout, err)
}

// querier is implemented by sql.DB and sql.Tx.
type querier interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func limitedExec(ctx context.Context, q querier, timeout time.Duration, pool *shutdown, query string, args []any) (sql.Result, error) {
	l := newLimit(ctx, timeout, pool)
	defer l.end()
	result, err := q.ExecContext(l.ctx, query, args...)
	return result, l.err(err)
}

func limitedQuery(ctx context.Context, q querier, timeout time.Duration, pool *shutdown, query string, args []any) (*poolRows, error) {
	l := newLimit(ctx, timeout, pool)
	rows, err := q.QueryContext(l.ctx, query, args...)
	if err != nil {
		defer l.end()
		return nil, l.err(err)
	}
	return &poolRows{rows, l}, nil
}

func limitedQueryRow(ctx context.Context, q querier, timeout time.Duration, pool *shutdown, query string, args []any) *poolRow {
	l := newLimit(ctx, timeout, pool)
	return &poolRow{q.QueryRowContext(l.ctx, query, args...), l}
}

// poolRow must be scanned, as a sql.Row.
type poolRow struct {
	row   *sql.Row
	limit *limit
}

func (r *poolRow) Scan(dest ...any) error {
	defer r.limit.end()
	return r.limit.err(r.row.Scan(dest...))
}

// poolRows must be closed.
type poolRows struct {
	*sql.Rows
	limit *limit
}

func (r *poolRows) Next() bool {
	r.limit.timer.Reset(r.limit.timeout)
	return r.Rows.Next()
}

func (r *poolRows) Err() error { return r.limit.err(r.Rows.Err()) }

func (r *poolRows) Close() error {
	defer r.limit.end()
	return r.Rows.Close()
}

// withTransfer returns p with a second more per MiB, for statements that carry up
// to n bytes in one value.
func (p *pool) withTransfer(n int64) *pool {
	return &pool{p.db, p.timeout + time.Duration(n>>20)*time.Second, p.end}
}

func (p *pool) Close() error { return p.db.Close() }

func (p *pool) Exec(query string, args ...any) (sql.Result, error) {
	return p.ExecContext(context.Background(), query, args...)
}

func (p *pool) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	return limitedExec(ctx, p.db, p.timeout, p.end, query, args)
}

func (p *pool) Query(query string, args ...any) (*poolRows, error) {
	return p.QueryContext(context.Background(), query, args...)
}

func (p *pool) QueryContext(ctx context.Context, query string, args ...any) (*poolRows, error) {
	return limitedQuery(ctx, p.db, p.timeout, p.end, query, args)
}

func (p *pool) QueryRow(query string, args ...any) *poolRow {
	return p.QueryRowContext(context.Background(), query, args...)
}

func (p *pool) QueryRowContext(ctx context.Context, query string, args ...any) *poolRow {
	return limitedQueryRow(ctx, p.db, p.timeout, p.end, query, args)
}

func (p *pool) Begin() (*poolTx, error) { return p.BeginTx(context.Background(), nil) }

// BeginTx starts a transaction that is rolled back when ctx ends.
func (p *pool) BeginTx(ctx context.Context, opts *sql.TxOptions) (*poolTx, error) {
	l := newLimit(ctx, p.timeout, p.end)
	tx, err := p.db.BeginTx(l.ctx, opts)
	if err == nil && !l.timer.Stop() {
		_ = tx.Rollback()
		err = errCallTimeout
	}
	if err != nil {
		defer l.end()
		return nil, l.err(err)
	}
	return &poolTx{tx, l}, nil
}

// beginDetached starts a transaction that outlives ctx, which only ends the
// wait for it.
func (p *pool) beginDetached(ctx context.Context) (*poolTx, error) {
	txCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	stop := context.AfterFunc(ctx, cancel)
	tx, err := p.BeginTx(txCtx, nil)
	if !stop() {
		if err == nil {
			_ = tx.Rollback()
		}
		err = ctx.Err()
	}
	if err != nil {
		cancel()
		return nil, err
	}
	context.AfterFunc(tx.limit.ctx, cancel) // Release txCtx with the transaction.
	return tx, nil
}

// poolTx is a transaction that must end with Commit or Rollback. Statements run
// on the embedded sql.Tx have no limit but their context's; it is for callbacks
// that take a sql.Tx.
type poolTx struct {
	*sql.Tx
	limit *limit // Its timer runs only while the transaction starts or ends.
}

func (t *poolTx) Exec(query string, args ...any) (sql.Result, error) {
	return t.ExecContext(context.Background(), query, args...)
}

func (t *poolTx) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	return limitedExec(ctx, t.Tx, t.limit.timeout, t.limit.pool, query, args)
}

func (t *poolTx) Query(query string, args ...any) (*poolRows, error) {
	return t.QueryContext(context.Background(), query, args...)
}

func (t *poolTx) QueryContext(ctx context.Context, query string, args ...any) (*poolRows, error) {
	return limitedQuery(ctx, t.Tx, t.limit.timeout, t.limit.pool, query, args)
}

func (t *poolTx) QueryRow(query string, args ...any) *poolRow {
	return t.QueryRowContext(context.Background(), query, args...)
}

func (t *poolTx) QueryRowContext(ctx context.Context, query string, args ...any) *poolRow {
	return limitedQueryRow(ctx, t.Tx, t.limit.timeout, t.limit.pool, query, args)
}

func (t *poolTx) Commit() error { return t.finish(t.Tx.Commit) }

func (t *poolTx) Rollback() error { return t.finish(t.Tx.Rollback) }

// finish relies on pgx ending a transaction with the context it began with.
func (t *poolTx) finish(end func() error) error {
	if t.limit.ctx.Err() == nil {
		t.limit.timer.Reset(t.limit.timeout)
	}
	err := end()
	if !errors.Is(err, sql.ErrTxDone) {
		err = t.limit.err(err)
	}
	t.limit.end()
	return err
}

// deleteBatch keeps each statement of deleteInBatches well below the limit.
const deleteBatch = 10000

// deleteInBatches repeats a DELETE that ends in a LIMIT parameter until no rows
// are left. In one statement, a large backlog could never be deleted within the
// time limit.
func deleteInBatches(ctx context.Context, q interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, query string, args ...any) (int64, error) {
	var total int64
	for {
		result, err := q.ExecContext(ctx, query, append(args[:len(args):len(args)], deleteBatch)...)
		if err != nil {
			return total, err
		}
		n, err := result.RowsAffected()
		total += n
		if err != nil || n < deleteBatch {
			return total, err
		}
	}
}
