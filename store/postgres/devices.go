package postgres

import (
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log"
	"maps"
	"strings"
	"time"

	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store"
)

// Devices stores provisioned device metadata.
type Devices struct{ db *sql.DB }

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
	rows, err := s.db.Query("SELECT payload FROM devices WHERE tenant=$1 AND endpoint>$2 ORDER BY endpoint", tenant, c.After)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	out := make([]store.Device, 0)
	for rows.Next() {
		var payload []byte
		var d store.Device
		if err := rows.Scan(&payload); err != nil {
			return nil, "", err
		}
		if err := json.Unmarshal(payload, &d); err != nil {
			return nil, "", err
		}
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
	if err := rows.Err(); err != nil {
		return nil, "", err
	}
	return out, "", nil
}

func (s *Devices) Delete(tenant, endpoint string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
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

func (s *Devices) Seen(tenant, endpoint string, at time.Time) {
	stamp := at.UTC().Format("2006-01-02T15:04:05.000000000Z")
	_, err := s.db.Exec("UPDATE devices SET payload=jsonb_set(payload, '{lastSeenAt}', to_jsonb($1::text)), last_seen=$1 WHERE tenant=$2 AND endpoint=$3 AND last_seen<$1", stamp, tenant, endpoint)
	if err != nil {
		log.Printf("postgres Seen tenant=%q endpoint=%q: %v", tenant, endpoint, err)
	}
}
