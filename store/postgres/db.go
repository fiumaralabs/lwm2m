package postgres

import (
	"time"

	"github.com/fiumaralabs/lwm2m/apiv1"
	"github.com/fiumaralabs/lwm2m/store"
)

// DefaultMaxConns is the connection limit of a pool opened with OpenDB. It
// leaves most of PostgreSQL's default of 100 connections free.
const DefaultMaxConns = 20

// DB owns the connection pool shared by the PostgreSQL stores.
type DB struct {
	db      *pool
	devices *Devices
}

// OpenDB connects and applies pending migrations. The pool is limited to
// DefaultMaxConns connections and each step of a call to DefaultCallTimeout;
// SetMaxConns and SetCallTimeout change that. Migrations have no time limit.
func OpenDB(dsn string) (*DB, error) {
	db := openPool(dsn)
	if err := migrate(db.db); err != nil {
		db.Close()
		return nil, err
	}
	d := &DB{db: db, devices: &Devices{db: db}}
	d.SetMaxConns(DefaultMaxConns)
	return d, nil
}

// SetMaxConns caps the shared pool at n connections; n must be positive. Call it
// before using the stores. Callers beyond the cap wait for a free connection, at
// most for the call timeout. ReplayDeviceCreate needs two connections and fails
// with a cap of 1. The pool keeps connections open between bursts and closes
// those that stay idle for five minutes or are half an hour old.
//
// Code in this package must not wait for a second connection while it holds one
// (an open transaction or unread rows): when every holder does that, none of them
// continues. ReplayDeviceCreate has to, so it takes one of replaySlots first.
func (d *DB) SetMaxConns(n int) {
	d.devices.replaySlots = make(chan struct{}, n/2)
	d.db.db.SetMaxOpenConns(n)
	d.db.db.SetMaxIdleConns(n)
	d.db.db.SetConnMaxIdleTime(5 * time.Minute)
	d.db.db.SetConnMaxLifetime(30 * time.Minute)
}

// SetCallTimeout limits how long a store waits for PostgreSQL, so that a dead
// connection or server makes calls fail instead of hang. timeout must be
// positive. Call it before using the stores. The limit applies to each step of a
// call: getting a connection and the first answer, and each further statement or
// row. Statements that carry firmware content get a second more per MiB. A
// context with an earlier deadline still ends a call earlier.
func (d *DB) SetCallTimeout(timeout time.Duration) { d.db.timeout = timeout }

// BeginShutdown tells the stores that the process is about to end. They keep
// working, but once a call reaches the call timeout, all calls in progress and
// all later ones fail at once. Without an answer from PostgreSQL, a shutdown
// then waits about one call timeout, however many calls it still has to make.
func (d *DB) BeginShutdown() { d.db.end.begun.Store(true) }

// Settings returns a settings store using the shared connection pool.
// Closing it also closes the shared pool; prefer DB.Close when sharing stores.
func (d *DB) Settings() *Settings { return &Settings{db: d.db} }

// APIKeys returns an API key store using the shared connection pool.
func (d *DB) APIKeys() *APIKeys { return &APIKeys{db: d.db} }

// Webhooks returns a webhook store using the shared connection pool.
func (d *DB) Webhooks() *Webhooks { return &Webhooks{db: d.db} }

// WebhookDeliveries returns a delivery history store using the shared connection pool.
func (d *DB) WebhookDeliveries() *WebhookDeliveries { return &WebhookDeliveries{db: d.db} }

// Operations returns an operations store using the shared connection pool.
func (d *DB) Operations() *Operations { return &Operations{db: d.db} }

// Events returns an event store using the shared connection pool.
func (d *DB) Events() *Events { return &Events{db: d.db} }

// Devices returns a device store using the shared connection pool.
func (d *DB) Devices() *Devices { return d.devices }

// Security returns a security store using the shared connection pool.
func (d *DB) Security() *SecurityStore { return &SecurityStore{db: d.db} }

// Observations returns an observation store using the shared connection pool.
func (d *DB) Observations() *Observations { return &Observations{db: d.db} }

// State returns a state store using the shared connection pool.
func (d *DB) State() store.State { return &State{db: d.db} }

// OSCORECredentials returns an OSCORE credential store using the shared pool.
func (d *DB) OSCORECredentials() store.OSCORECredentials {
	return &OSCORECredentials{db: d.db, devices: d.devices}
}

// DTLSSessions returns an unbound DTLS session store using the shared pool.
func (d *DB) DTLSSessions() store.DTLSSessionStore { return &DTLSSessions{db: d.db} }

// Tenants returns a tenant store using the shared connection pool.
func (d *DB) Tenants() apiv1.TenantStore { return &Tenants{db: d.db} }

// Close releases the shared connection pool and invalidates its stores.
func (d *DB) Close() error { return d.db.Close() }
