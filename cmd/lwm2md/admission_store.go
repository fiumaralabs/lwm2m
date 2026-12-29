package main

import (
	"context"
	"database/sql"
	"time"

	"github.com/fiumaralabs/lwm2m/admission"
	"github.com/fiumaralabs/lwm2m/apiv1"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store/postgres"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
)

// admissionStore is what the hook needs from the SQLite and PostgreSQL stores.
// Opening a receipt run is separate because the stores return different types.
type admissionStore interface {
	admission.BindingStore
	admission.PendingBindingStore
	apiv1.UplinkReceiptStore
	apiv1.UplinkReceiptGapStore

	Close() error
	AdmittedIdentities(ctx context.Context, tenant string) ([]string, error)
	IsAdmitted(ctx context.Context, tenant, identity, fingerprint string) (bool, error)
	GrandfatherIdentities(ctx context.Context, tenant string, identities []string) error
	CommitRestored(ctx context.Context, effect func(*sql.Tx) error) error
	CommitExisting(ctx context.Context, exchangeID, tenant, identity, fingerprint, requestDigest string, effect func(*sql.Tx) error) error
	CommitAdmitted(ctx context.Context, b admission.Binding, r admission.Receipt, effect func(*sql.Tx) error) error

	LatestUplinkReceiptTime(ctx context.Context) (time.Time, error)
	HasUplink(ctx context.Context, tenant, identity, exchange string, at time.Time) (bool, error)
	RecordUplink(ctx context.Context, tenant, identity, exchange, operation string, at time.Time) (bool, error)
	RecordCompletedUplinkBytes(ctx context.Context, tenant, identity, exchange, operation string, at, firstAccepted time.Time, payloadBytes int) (bool, error)
	RecordReceiptGap(ctx context.Context, tenant string, from, to time.Time, reason string) error
	MarkPendingReceiptGap(ctx context.Context, tenant string, from, to time.Time, reason string) error
	BeginReceiptEffect() (func(), error)
	AdvanceReceiptRun(ctx context.Context, at time.Time) error
}

type receiptRun interface {
	CloseRunIfNoPending(ctx context.Context) error
}

// Registrations is a durable registration store whose writes can join an
// admission transaction. admittingRegistrations embeds it, so a store's other
// optional server interfaces are visible to the server only if listed here.
type Registrations interface {
	server.Store
	server.CommittedRegistrationPublisher
	pendingReceiptStore
	AddTx(ctx context.Context, tx *sql.Tx, reg *server.Registration) (*server.Registration, error)
}

type uplinkWatermarkStore interface {
	apiv1.UplinkWatermarkStore
	AdvanceUplinkWatermark(ctx context.Context, at time.Time) error
}

var (
	_ admissionStore       = (*admission.SQLiteBindingStore)(nil)
	_ admissionStore       = (*postgres.AdmissionStore)(nil)
	_ Registrations        = (*sqlite.Registrations)(nil)
	_ Registrations        = (*postgres.Registrations)(nil)
	_ uplinkWatermarkStore = (*sqlite.Devices)(nil)
	_ uplinkWatermarkStore = (*postgresDevices)(nil)
)

// postgresAdmission owns the connection pool that its store borrows.
type postgresAdmission struct {
	*postgres.AdmissionStore
	db *postgres.DB
}

func (s *postgresAdmission) Close() error { return s.db.Close() }

// store returns the configured store, or nil when the hook has none.
func (h *admissionHook) store() admissionStore {
	switch {
	case h.postgres != nil:
		return h.postgres
	case h.bindings != nil:
		return h.bindings
	}
	return nil
}

func (h *admissionHook) openRun(ctx context.Context) (receiptRun, error) {
	if h.postgres != nil {
		return h.postgres.OpenRun(ctx)
	}
	return h.bindings.OpenRun(ctx)
}

// retainIdentity makes a default-tenant identity durable in the caller's transaction.
func (h *admissionHook) retainIdentity(ctx context.Context, tx *sql.Tx, id string) error {
	query := `INSERT INTO admission_stable_identities (tenant_id,identity_id) SELECT 'default',? WHERE NOT EXISTS (SELECT 1 FROM admission_stable_identities WHERE tenant_id='default' AND identity_id=?)`
	args := []any{id, id}
	if h.postgres != nil {
		query, args = `INSERT INTO admission_stable_identities (tenant_id,identity_id) VALUES ('default',$1) ON CONFLICT DO NOTHING`, args[:1]
	}
	_, err := tx.ExecContext(ctx, query, args...)
	return err
}
