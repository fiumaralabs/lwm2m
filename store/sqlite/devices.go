package sqlite

import (
	"database/sql"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"strings"
	"time"

	"github.com/fiumaralabs/lwm2m/store"
	modernsqlite "modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

//go:embed 001_devices.sql
var migration string

//go:embed 002_operations.sql
var operationsMigration string

//go:embed 003_events.sql
var eventsMigration string

//go:embed 004_webhooks_settings.sql
var webhooksSettingsMigration string

//go:embed 005_api_keys.sql
var apiKeysMigration string

//go:embed 006_security.sql
var securityMigration string

//go:embed 007_observations.sql
var observationsMigration string

//go:embed 008_audit.sql
var auditMigration string

//go:embed 009_timeseries.sql
var timeSeriesMigration string

//go:embed 010_models.sql
var modelsMigration string

//go:embed 011_tenants.sql
var tenantsMigration string

//go:embed 012_operations_window.sql
var operationsWindowMigration string

//go:embed 013_firmware.sql
var firmwareMigration string

//go:embed 016_device_profile_replays.sql
var deviceProfileReplaysMigration string

//go:embed 014_device_profiles.sql
var deviceProfilesMigration string

//go:embed 017_jobs.sql
var jobsMigration string

//go:embed 020_job_replays.sql
var jobReplaysMigration string

//go:embed 018_firmware_updates.sql
var firmwareUpdatesMigration string

//go:embed 019_bootstrap_sessions.sql
var bootstrapSessionsMigration string

//go:embed 021_trust_anchors.sql
var trustAnchorsMigration string

//go:embed 022_est_config.sql
var estConfigMigration string

//go:embed 023_bootstrap_credentials.sql
var bootstrapCredentialsMigration string

//go:embed 028_device_profile.sql
var deviceProfileMigration string

//go:embed 029_operation_job_steps.sql
var operationJobStepsMigration string

//go:embed 030_bootstrap_configs.sql
var bootstrapConfigsMigration string

//go:embed 031_registrations.sql
var registrationsMigration string

//go:embed 034_webhook_deliveries.sql
var webhookDeliveriesMigration string

//go:embed 035_state.sql
var stateMigration string

//go:embed 036_firmware_content.sql
var firmwareContentMigration string

//go:embed 037_job_claim_leases.sql
var jobClaimLeasesMigration string

//go:embed 039_dtls_sessions.sql
var dtlsSessionsMigration string

type Devices struct {
	credentialCommitBarrier store.CredentialCommitBarrier
	db                      *sql.DB
	registrations           *Registrations
	deviceCreateHook        func(string) error
}
type deviceCursor struct {
	Tenant, Q, Status *string
	After             string
}

func (s *Devices) List(tenant string, f store.DeviceFilter, cursor string, limit int) ([]store.Device, string, error) {
	var c deviceCursor
	if limit < 1 || limit > 500 {
		return nil, "", store.ErrDeviceCursor
	}
	if cursor != "" {
		b, err := base64.RawURLEncoding.DecodeString(cursor)
		if err != nil || json.Unmarshal(b, &c) != nil || c.Tenant == nil || c.Q == nil || c.Status == nil || *c.Tenant != tenant || *c.Q != f.Q || *c.Status != f.Status || c.After == "" {
			return nil, "", store.ErrDeviceCursor
		}
	}
	var payload string
	var items []store.Device
	err := s.db.QueryRow("SELECT json_group_array(json(payload)) FROM (SELECT payload FROM devices WHERE tenant=? AND endpoint>? ORDER BY endpoint)", tenant, c.After).Scan(&payload)
	if err != nil {
		return nil, "", err
	}
	if err = json.Unmarshal([]byte(payload), &items); err != nil {
		return nil, "", err
	}
	out := make([]store.Device, 0)
	for _, d := range items {
		if (!strings.Contains(d.Endpoint, f.Q) && !strings.Contains(d.Name, f.Q)) || (f.Status != "" && (f.StatusOf == nil || f.StatusOf(d) != f.Status)) {
			continue
		}
		if len(out) == limit {
			c = deviceCursor{Tenant: &tenant, Q: &f.Q, Status: &f.Status, After: out[len(out)-1].Endpoint}
			b, _ := json.Marshal(c)
			return out, base64.RawURLEncoding.EncodeToString(b), nil
		}
		out = append(out, d)
	}
	return out, "", nil
}

func Open(path string) (*Devices, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err = db.Exec("PRAGMA busy_timeout=5000"); err != nil {
		db.Close()
		return nil, err
	}
	s := &Devices{db: db}
	s.registrations = &Registrations{db: db, live: make(map[string]liveRegistration)}
	// A deferred migration transaction may fail immediately when upgrading its
	// read lock, even with busy_timeout set. Retry the whole rolled-back
	// transaction, but only for SQLite contention and within a bounded window.
	deadline := time.Now().Add(5 * time.Second)
	for {
		err = s.migrate()
		if err == nil {
			return s, nil
		}
		var sqliteErr *modernsqlite.Error
		if !errors.As(err, &sqliteErr) || sqliteErr.Code()&0xff != sqlite3.SQLITE_BUSY || !time.Now().Before(deadline) {
			db.Close()
			return nil, err
		}
		time.Sleep(20 * time.Millisecond)
	}
}
func (s *Devices) migrate() error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var version int
	if err = tx.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	if version < 0 || version > 23 {
		return fmt.Errorf("unsupported SQLite schema version %d", version)
	}
	if version == 0 {
		if _, err = tx.Exec(migration); err != nil {
			return err
		}
	}
	if version < 2 {
		if _, err = tx.Exec(operationsMigration); err != nil {
			return err
		}
	}
	if version < 3 {
		if _, err = tx.Exec(eventsMigration); err != nil {
			return err
		}
	}
	if version < 4 {
		if _, err = tx.Exec(webhooksSettingsMigration); err != nil {
			return err
		}
	}
	if version < 5 {
		if _, err = tx.Exec(apiKeysMigration); err != nil {
			return err
		}
	}
	if version < 6 {
		if _, err = tx.Exec(securityMigration); err != nil {
			return err
		}
	}
	if version < 7 {
		if _, err = tx.Exec(observationsMigration); err != nil {
			return err
		}
	}
	if version < 8 {
		if _, err = tx.Exec(auditMigration); err != nil {
			return err
		}
	}
	if version < 9 {
		if _, err = tx.Exec(timeSeriesMigration); err != nil {
			return err
		}
	}
	if version < 10 {
		if _, err = tx.Exec(modelsMigration); err != nil {
			return err
		}
	}
	if version < 11 {
		if _, err = tx.Exec(tenantsMigration); err != nil {
			return err
		}
	}
	if version < 12 {
		if _, err = tx.Exec(operationsWindowMigration); err != nil {
			return err
		}
	}
	if version < 13 {
		if _, err = tx.Exec(firmwareMigration); err != nil {
			return err
		}
	}
	if version < 14 {
		if _, err = tx.Exec(deviceProfilesMigration); err != nil {
			return err
		}
	}
	if version < 15 {
		if _, err = tx.Exec(securityUpdatedAtMigration); err != nil {
			return err
		}
	}
	if version < 16 {
		if _, err = tx.Exec(deviceProfileReplaysMigration); err != nil {
			return err
		}
	}
	if version < 17 {
		if _, err = tx.Exec(jobsMigration); err != nil {
			return err
		}
	}
	if version < 18 {
		if _, err = tx.Exec(firmwareUpdatesMigration); err != nil {
			return err
		}
	}
	if version < 19 {
		if _, err = tx.Exec(bootstrapSessionsMigration); err != nil {
			return err
		}
	}
	if version < 20 {
		if _, err = tx.Exec(jobReplaysMigration); err != nil {
			return err
		}
	}
	if version < 21 {
		if _, err = tx.Exec(trustAnchorsMigration); err != nil {
			return err
		}
	}
	if version < 22 {
		if _, err = tx.Exec(estConfigMigration); err != nil {
			return err
		}
	}
	if version < 23 {
		if _, err = tx.Exec(bootstrapCredentialsMigration); err != nil {
			return err
		}
	}
	// Migration 026 is additive. Leave user_version at 23 until the reserved
	// migrations 024 and 025 land, so they cannot be skipped on upgrade.
	if _, err = tx.Exec(deviceCreateMigration); err != nil {
		return err
	}
	// 027 is also additive while migrations 024 and 025 remain reserved.
	if _, err = tx.Exec(deviceReplayMigration); err != nil {
		return err
	}
	// 028 is idempotent while 024 and 025 remain reserved.
	if _, err = tx.Exec(deviceProfileMigration); err != nil {
		return err
	}
	if _, err = tx.Exec(operationJobStepsMigration); err != nil {
		return err
	}
	if _, err = tx.Exec(bootstrapConfigsMigration); err != nil {
		return err
	}
	if _, err = tx.Exec(registrationsMigration); err != nil {
		return err
	}
	if _, err = tx.Exec(smsCountersMigration); err != nil {
		return err
	}
	if _, err = tx.Exec(oscoreSequencesMigration); err != nil {
		return err
	}
	if _, err = tx.Exec(webhookDeliveriesMigration); err != nil {
		return err
	}
	if _, err = tx.Exec(stateMigration); err != nil {
		return err
	}
	if _, err = tx.Exec(firmwareContentMigration); err != nil {
		return err
	}
	if _, err = tx.Exec(`CREATE TABLE IF NOT EXISTS firmware_delivery_usage (tenant TEXT NOT NULL, day TEXT NOT NULL, bytes INTEGER NOT NULL, PRIMARY KEY (tenant, day))`); err != nil {
		return err
	}
	if _, err = tx.Exec(jobClaimLeasesMigration); err != nil {
		return err
	}
	if _, err = tx.Exec(dtlsSessionsMigration); err != nil {
		return err
	}
	if _, err = tx.Exec(credentialGenerationMigration); err != nil {
		return err
	}
	if _, err = tx.Exec(`CREATE TABLE IF NOT EXISTS uplink_watermark (id INTEGER PRIMARY KEY CHECK(id=1), start_ns INTEGER NOT NULL, watermark_ns INTEGER NOT NULL)`); err != nil {
		return err
	}
	if _, err = tx.Exec(`CREATE TABLE IF NOT EXISTS notify_pending_receipts (tenant TEXT NOT NULL, endpoint TEXT NOT NULL, exchange TEXT NOT NULL, accepted_ns INTEGER NOT NULL, PRIMARY KEY (tenant, endpoint, exchange))`); err != nil {
		return err
	}
	if _, err = tx.Exec(`CREATE INDEX IF NOT EXISTS notify_pending_receipts_accepted ON notify_pending_receipts(accepted_ns)`); err != nil {
		return err
	}
	if err = migrateEventReceiptKey(tx); err != nil {
		return err
	}
	if err = migrateTimeSeriesReceiptKey(tx); err != nil {
		return err
	}
	if _, err = tx.Exec(observationReceiptsMigration); err != nil {
		return err
	}
	if err = migrateAuditRequestID(tx); err != nil {
		return err
	}
	return tx.Commit()
}
func (s *Devices) Close() error { return s.db.Close() }
func (s *Devices) Create(tenant string, d store.Device) (store.Device, error) {
	d.CreatedAt = time.Now().UTC()
	d.UpdatedAt = d.CreatedAt
	d.LastSeenAt = nil
	d.Labels = maps.Collect(maps.All(d.Labels))
	payload, _ := json.Marshal(d) // Device contains only JSON-safe values; timestamps were reset above.
	err := s.db.QueryRow("INSERT INTO devices(tenant,endpoint,payload) VALUES(?,?,?) ON CONFLICT(tenant,endpoint) DO NOTHING RETURNING endpoint", tenant, d.Endpoint, string(payload)).Scan(&d.Endpoint)
	if err == sql.ErrNoRows {
		return store.Device{}, store.ErrDeviceExists
	}
	return d, err
}
func (s *Devices) Get(tenant, endpoint string) (store.Device, error) {
	var payload string
	var d store.Device
	err := s.db.QueryRow("SELECT payload FROM devices WHERE tenant=? AND endpoint=?", tenant, endpoint).Scan(&payload)
	if err == sql.ErrNoRows {
		return d, store.ErrDeviceNotFound
	}
	if err == nil {
		err = json.Unmarshal([]byte(payload), &d)
	}
	return d, err
}
func (s *Devices) SetProfile(tenant, endpoint, profile string) (store.Device, error) {
	var payload string
	var d store.Device
	err := s.db.QueryRow(`UPDATE devices SET payload=json_set(payload,'$.profile',?,'$.updatedAt',?) WHERE tenant=? AND endpoint=? RETURNING payload`, profile, time.Now().UTC().Format(time.RFC3339Nano), tenant, endpoint).Scan(&payload)
	if err == sql.ErrNoRows {
		return d, store.ErrDeviceNotFound
	}
	if err == nil {
		err = json.Unmarshal([]byte(payload), &d)
	}
	return d, err
}
func (s *Devices) PatchDevice(tenant, endpoint string, p store.DevicePatch) (store.Device, error) {
	query := "UPDATE devices SET payload=json_set(payload"
	args := []any{}
	if p.Name != nil {
		query += ", '$.name', ?"
		args = append(args, *p.Name)
	}
	if p.Profile != nil {
		query += ", '$.profile', ?"
		args = append(args, *p.Profile)
	}
	if p.Labels != nil {
		b, err := json.Marshal(*p.Labels)
		if err != nil {
			return store.Device{}, err
		}
		query += ", '$.labels', json(?)"
		args = append(args, string(b))
	}
	query += ", '$.updatedAt', ?) WHERE tenant=? AND endpoint=? RETURNING payload"
	args = append(args, time.Now().UTC().Format(time.RFC3339Nano), tenant, endpoint)
	var payload string
	var d store.Device
	err := s.db.QueryRow(query, args...).Scan(&payload)
	if err == sql.ErrNoRows {
		return d, store.ErrDeviceNotFound
	}
	if err == nil {
		err = json.Unmarshal([]byte(payload), &d)
	}
	return d, err
}
func (s *Devices) Delete(tenant, endpoint string) error {
	if s.credentialCommitBarrier != nil {
		s.credentialCommitBarrier.Lock()
		defer s.credentialCommitBarrier.Unlock()
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	result, err := tx.Exec("DELETE FROM devices WHERE tenant=? AND endpoint=?", tenant, endpoint)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return store.ErrDeviceNotFound
	}
	var ambiguous bool
	if err = tx.QueryRow("SELECT EXISTS(SELECT 1 FROM devices WHERE endpoint=?) AND EXISTS(SELECT 1 FROM security WHERE endpoint=?)", endpoint, endpoint).Scan(&ambiguous); err != nil {
		return errors.New("sqlite: cannot determine security credential owner")
	}
	if ambiguous {
		return errors.New("sqlite: ambiguous security credential owner")
	}
	if _, err = tx.Exec("DELETE FROM security WHERE endpoint=?", endpoint); err != nil {
		return errors.New("sqlite: security credential removal failed")
	}
	if _, err = tx.Exec("DELETE FROM bootstrap_credentials WHERE tenant=? AND endpoint=?", tenant, endpoint); err != nil {
		return err
	}
	return tx.Commit()
}
func (s *Devices) Seen(tenant, endpoint string, at time.Time) {
	stamp := at.UTC().Format("2006-01-02T15:04:05.000000000Z")
	_, err := s.db.Exec("UPDATE devices SET payload=json_set(payload,'$.lastSeenAt',?),last_seen=? WHERE tenant=? AND endpoint=? AND last_seen<?", stamp, stamp, tenant, endpoint, stamp)
	if err != nil {
		log.Printf("sqlite Seen tenant=%q endpoint=%q: %v", tenant, endpoint, err)
	}
}
