package postgres

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log"
	"maps"
	"reflect"
	"strings"
	"time"

	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store"
	"github.com/jackc/pgx/v5/pgconn"
)

// Devices stores provisioned device metadata.
type Devices struct {
	db                      *sql.DB
	deviceCreateHook        func(string) error
	credentialCommitBarrier store.CredentialCommitBarrier
	replaySlots             chan struct{} // See DB.SetMaxConns.
}

var _ store.Devices = (*Devices)(nil)

// OwnsSecurity reports whether security uses the same connection pool.
func (s *Devices) OwnsSecurity(security server.SecurityStore) bool {
	other, ok := security.(*SecurityStore)
	return ok && other != nil && other.db == s.db
}

// OwnsOSCORECredentials reports whether credentials use the same connection pool.
func (s *Devices) OwnsOSCORECredentials(credentials store.OSCORECredentials) bool {
	other, ok := credentials.(*OSCORECredentials)
	return ok && other != nil && other.db == s.db
}

type deviceCursor struct {
	Tenant, Q, Status *string
	After             string
}

func (s *Devices) Create(tenant string, d store.Device) (store.Device, error) {
	d.CreatedAt = time.Now().UTC()
	d.UpdatedAt = d.CreatedAt
	d.LastSeenAt = nil
	d.Labels = maps.Collect(maps.All(d.Labels))
	payload, err := json.Marshal(d)
	if err != nil {
		return store.Device{}, err
	}
	err = s.db.QueryRow("INSERT INTO devices(tenant, endpoint, payload) VALUES($1,$2,$3) ON CONFLICT DO NOTHING RETURNING endpoint", tenant, d.Endpoint, string(payload)).Scan(&d.Endpoint)
	if err == sql.ErrNoRows {
		return store.Device{}, store.ErrDeviceExists
	}
	return d, err
}

func (s *Devices) Get(tenant, endpoint string) (store.Device, error) {
	var payload []byte
	var d store.Device
	err := s.db.QueryRow("SELECT payload FROM devices WHERE tenant=$1 AND endpoint=$2", tenant, endpoint).Scan(&payload)
	if err == sql.ErrNoRows {
		return d, store.ErrDeviceNotFound
	}
	if err == nil {
		err = json.Unmarshal(payload, &d)
	}
	return d, err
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
	out := make([]store.Device, 0)
	for after := c.After; ; {
		// StatusOf can look up the registration, which takes another connection.
		// Read a batch and release this one first.
		batch, err := s.listBatch(tenant, after)
		if err != nil {
			return nil, "", err
		}
		for _, d := range batch {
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
		if len(batch) < deviceListBatch {
			return out, "", nil
		}
		after = batch[len(batch)-1].Endpoint
	}
}

const deviceListBatch = 501 // The largest page, and one to see whether more follow.

func (s *Devices) listBatch(tenant, after string) ([]store.Device, error) {
	rows, err := s.db.Query("SELECT payload FROM devices WHERE tenant=$1 AND endpoint>$2 ORDER BY endpoint LIMIT $3", tenant, after, deviceListBatch)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.Device
	for rows.Next() {
		var payload []byte
		var d store.Device
		if err := rows.Scan(&payload); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(payload, &d); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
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
	// Match the table-lock order of credential-set operations before locking rows.
	if _, err := tx.Exec(`LOCK TABLE devices IN ROW EXCLUSIVE MODE`); err != nil {
		return err
	}
	// Credential triggers lock the generation row after their credential row.
	// Take those locks first so deletion follows the same order.
	if _, err := tx.Exec(`SELECT 1 FROM security WHERE endpoint=$1 FOR UPDATE`, endpoint); err != nil {
		return errors.New("postgres: security credential removal failed")
	}
	if _, err := tx.Exec(`SELECT 1 FROM oscore_credentials WHERE tenant=$1 AND endpoint=$2 FOR UPDATE`, tenant, endpoint); err != nil {
		return errors.New("postgres: OSCORE credential removal failed")
	}
	result, err := tx.Exec("DELETE FROM devices WHERE tenant=$1 AND endpoint=$2", tenant, endpoint)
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
	if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM devices WHERE endpoint=$1) AND EXISTS(SELECT 1 FROM security WHERE endpoint=$1)", endpoint).Scan(&ambiguous); err != nil {
		return errors.New("postgres: cannot determine security credential owner")
	}
	if ambiguous {
		return errors.New("postgres: ambiguous security credential owner")
	}
	if _, err := tx.Exec("DELETE FROM security WHERE endpoint=$1", endpoint); err != nil {
		return errors.New("postgres: security credential removal failed")
	}
	if _, err := tx.Exec("DELETE FROM oscore_credentials WHERE tenant=$1 AND endpoint=$2", tenant, endpoint); err != nil {
		return errors.New("postgres: OSCORE credential removal failed")
	}
	return tx.Commit()
}

var _ store.DeviceSecurityCreateStore = (*Devices)(nil)
var _ store.DeviceBootstrapCreateStore = (*Devices)(nil)

func (s *Devices) CreateDeviceWithSecurity(ctx context.Context, tenant, id, fingerprint string, d store.Device, security server.SecurityInfo) (store.DeviceCreateOutcome, bool, error) {
	return s.createWithSecurity(ctx, tenant, id, fingerprint, d, &security, nil)
}

func (s *Devices) CreateDeviceWithSecurityAndBootstrap(ctx context.Context, tenant, id, fingerprint string, d store.Device, security server.SecurityInfo, config json.RawMessage) (store.DeviceCreateOutcome, bool, error) {
	if config == nil {
		return store.DeviceCreateOutcome{}, false, errors.New("store: missing bootstrap config")
	}
	if reflect.DeepEqual(security, server.SecurityInfo{}) {
		return s.createWithSecurity(ctx, tenant, id, fingerprint, d, nil, config)
	}
	return s.createWithSecurity(ctx, tenant, id, fingerprint, d, &security, config)
}

func (s *Devices) createWithSecurity(ctx context.Context, tenant, id, fingerprint string, d store.Device, security *server.SecurityInfo, config json.RawMessage) (store.DeviceCreateOutcome, bool, error) {
	var out store.DeviceCreateOutcome
	var inserted, committed bool
	d = newDevice(d)
	writeDeviceReplay := renderDeviceReplay(ctx, tenant, d)
	err := s.withDeviceCreate(ctx, func(tx *sql.Tx) error {
		existing, err := readDeviceCreate(ctx, tx, tenant, id)
		if err == nil {
			out = existing
			return checkDeviceCreateReplay(out, fingerprint)
		}
		if !errors.Is(err, store.ErrNotFound) {
			return err
		}
		if security != nil {
			if security.Endpoint != d.Endpoint {
				return errors.New("store: security endpoint mismatch")
			}
			if len(security.PublicKey) != 0 {
				return server.ErrRPKUnsupported
			}
		}
		if _, err := tx.ExecContext(ctx, `LOCK TABLE security, bootstrap_configs IN SHARE ROW EXCLUSIVE MODE`); err != nil {
			return err
		}
		var exists bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM devices WHERE endpoint=$1)`, d.Endpoint).Scan(&exists); err != nil {
			return err
		}
		var payload []byte
		if exists {
			out = newDeviceCreateOutcome(tenant, id, fingerprint, "not-created", "endpoint-conflict")
		} else {
			if config != nil {
				if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM bootstrap_configs WHERE tenant=$1 AND endpoint=$2)`, tenant, d.Endpoint).Scan(&exists); err != nil {
					return err
				}
				if exists {
					return store.ErrBootstrapConfigExists
				}
			}
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM security WHERE endpoint=$1)`, d.Endpoint).Scan(&exists); err != nil {
				return err
			}
			if exists {
				return store.ErrCredentialExists
			}
			payload, err = json.Marshal(d)
			if err != nil {
				return err
			}
			if _, err = tx.ExecContext(ctx, `INSERT INTO devices(tenant,endpoint,payload) VALUES($1,$2,$3)`, tenant, d.Endpoint, string(payload)); err != nil {
				return err
			}
			if err = s.createHook("after-device"); err != nil {
				return err
			}
			if security != nil {
				_, err = tx.ExecContext(ctx, `INSERT INTO security(endpoint,psk_identity,psk_key,x509,updated_at) VALUES($1,$2,$3,$4,$5)`, security.Endpoint, security.PSKIdentity, security.PSKKey, security.X509, time.Now().UTC())
				if err != nil {
					var pgerr *pgconn.PgError
					if errors.As(err, &pgerr) && pgerr.Code == "23505" && pgerr.ConstraintName == "security_psk_identity" {
						return server.ErrDuplicatePSKIdentity
					}
					return errors.New("postgres: security credential write failed")
				}
				if err = s.createHook("after-security"); err != nil {
					return err
				}
			}
			if config != nil {
				if _, err = tx.ExecContext(ctx, `INSERT INTO bootstrap_configs(tenant,endpoint,config) VALUES($1,$2,$3)`, tenant, d.Endpoint, []byte(config)); err != nil {
					return err
				}
				if err = s.createHook("after-bootstrap"); err != nil {
					return err
				}
			}
			out = newDeviceCreateOutcome(tenant, id, fingerprint, "committed", "")
			out.Endpoint = d.Endpoint
			committed = true
			if err := writeDeviceReplay(tx); err != nil {
				return err
			}
		}
		if err := writeDeviceCreate(ctx, tx, out, payload); err != nil {
			return err
		}
		if err := s.createHook("before-commit"); err != nil {
			return err
		}
		inserted = true
		return nil
	})
	if err != nil {
		return store.DeviceCreateOutcome{}, false, err
	}
	if committed {
		store.CaptureDeviceCreate(ctx, d)
	}
	return out, inserted, nil
}

func (s *Devices) createHook(point string) error {
	if s.deviceCreateHook != nil {
		return s.deviceCreateHook(point)
	}
	return nil
}

func (s *Devices) PutBootstrapConfig(ctx context.Context, tenant, endpoint string, config json.RawMessage) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO bootstrap_configs(tenant,endpoint,config) VALUES($1,$2,$3) ON CONFLICT(tenant,endpoint) DO UPDATE SET config=excluded.config`, tenant, endpoint, []byte(config))
	return err
}

func (s *Devices) GetBootstrapConfig(ctx context.Context, tenant, endpoint string) (json.RawMessage, bool, error) {
	var b []byte
	err := s.db.QueryRowContext(ctx, `SELECT config FROM bootstrap_configs WHERE tenant=$1 AND endpoint=$2`, tenant, endpoint).Scan(&b)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	return b, err == nil, err
}

func (s *Devices) DeleteBootstrapConfig(ctx context.Context, tenant, endpoint string) (bool, error) {
	result, err := s.db.ExecContext(ctx, `DELETE FROM bootstrap_configs WHERE tenant=$1 AND endpoint=$2`, tenant, endpoint)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n != 0, err
}

func (s *Devices) Seen(tenant, endpoint string, at time.Time) {
	stamp := at.UTC().Format("2006-01-02T15:04:05.000000000Z")
	_, err := s.db.Exec("UPDATE devices SET payload=jsonb_set(payload, '{lastSeenAt}', to_jsonb($1::text)), last_seen=$1 WHERE tenant=$2 AND endpoint=$3 AND last_seen<$1", stamp, tenant, endpoint)
	if err != nil {
		log.Printf("postgres Seen tenant=%q endpoint=%q: %v", tenant, endpoint, err)
	}
}
