package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/fiumaralabs/lwm2m/store"
)

var _ store.DeviceCreateStore = (*Devices)(nil)

// Lock both tables in a consistent order, including across independent pools.
func (s *Devices) withDeviceCreate(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `LOCK TABLE devices, device_create_outcomes IN SHARE ROW EXCLUSIVE MODE`); err != nil {
		return err
	}
	if err = fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

type outcomeQuery interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func readDeviceCreate(ctx context.Context, q outcomeQuery, tenant, id string) (store.DeviceCreateOutcome, error) {
	var o store.DeviceCreateOutcome
	var payload []byte
	err := q.QueryRowContext(ctx, `SELECT payload FROM device_create_outcomes WHERE tenant=$1 AND operation_id=$2`, tenant, id).Scan(&payload)
	if errors.Is(err, sql.ErrNoRows) {
		return o, store.ErrNotFound
	}
	if err == nil {
		err = json.Unmarshal(payload, &o)
	}
	return o, err
}

func writeDeviceCreate(ctx context.Context, tx *sql.Tx, o store.DeviceCreateOutcome, device []byte) error {
	payload, err := json.Marshal(o)
	if err != nil {
		return err
	}
	var deviceJSON any
	if device != nil {
		deviceJSON = string(device)
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO device_create_outcomes(tenant,operation_id,fingerprint,status,reason,payload,device_payload,created_at) VALUES($1,$2,$3,$4,$5,$6,$7,$8)`, o.Tenant, o.OperationID, o.Fingerprint, o.Status, o.Reason, string(payload), deviceJSON, o.CreatedAt)
	return err
}

func newDeviceCreateOutcome(tenant, id, fingerprint, status, reason string) store.DeviceCreateOutcome {
	now := time.Now().UTC()
	return store.DeviceCreateOutcome{Tenant: tenant, OperationID: id, Fingerprint: fingerprint, Status: status, Reason: reason, CreatedAt: now, CompletedAt: now}
}

func checkDeviceCreateReplay(o store.DeviceCreateOutcome, fingerprint string) error {
	if o.Reason != "fenced" && o.Fingerprint != fingerprint {
		return store.ErrOperationIDReused
	}
	return nil
}

func (s *Devices) CreateDeviceWithOutcome(ctx context.Context, tenant, id, fingerprint string, d store.Device) (store.DeviceCreateOutcome, bool, error) {
	var out store.DeviceCreateOutcome
	var inserted, committed bool
	err := s.withDeviceCreate(ctx, func(tx *sql.Tx) error {
		existing, err := readDeviceCreate(ctx, tx, tenant, id)
		if err == nil {
			out = existing
			return checkDeviceCreateReplay(out, fingerprint)
		}
		if !errors.Is(err, store.ErrNotFound) {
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
			now := time.Now().UTC()
			d.CreatedAt, d.UpdatedAt, d.LastSeenAt = now, now, nil
			if d.Labels == nil {
				d.Labels = map[string]string{}
			}
			payload, err = json.Marshal(d)
			if err != nil {
				return err
			}
			if _, err = tx.ExecContext(ctx, `INSERT INTO devices(tenant,endpoint,payload) VALUES($1,$2,$3)`, tenant, d.Endpoint, string(payload)); err != nil {
				return err
			}
			out = newDeviceCreateOutcome(tenant, id, fingerprint, "committed", "")
			out.Endpoint = d.Endpoint
			committed = true
			if err := writeDeviceReplay(ctx, tx, tenant, d); err != nil {
				return err
			}
		}
		if err := writeDeviceCreate(ctx, tx, out, payload); err != nil {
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

func (s *Devices) RecordDeviceCreateNotCreated(ctx context.Context, tenant, id, fingerprint, reason string) (store.DeviceCreateOutcome, bool, error) {
	var out store.DeviceCreateOutcome
	var inserted bool
	err := s.withDeviceCreate(ctx, func(tx *sql.Tx) error {
		existing, err := readDeviceCreate(ctx, tx, tenant, id)
		if err == nil {
			out = existing
			return checkDeviceCreateReplay(out, fingerprint)
		}
		if !errors.Is(err, store.ErrNotFound) {
			return err
		}
		out = newDeviceCreateOutcome(tenant, id, fingerprint, "not-created", reason)
		if err := writeDeviceCreate(ctx, tx, out, nil); err != nil {
			return err
		}
		inserted = true
		return nil
	})
	if err != nil {
		return store.DeviceCreateOutcome{}, false, err
	}
	return out, inserted, nil
}

func (s *Devices) GetDeviceCreate(ctx context.Context, tenant, id string) (store.DeviceCreateOutcome, error) {
	return readDeviceCreate(ctx, s.db, tenant, id)
}

func (s *Devices) GetOrFenceDeviceCreate(ctx context.Context, tenant, id string) (store.DeviceCreateOutcome, error) {
	var out store.DeviceCreateOutcome
	err := s.withDeviceCreate(ctx, func(tx *sql.Tx) error {
		existing, err := readDeviceCreate(ctx, tx, tenant, id)
		if err == nil {
			out = existing
			return nil
		}
		if !errors.Is(err, store.ErrNotFound) {
			return err
		}
		out = newDeviceCreateOutcome(tenant, id, "", "not-created", "fenced")
		return writeDeviceCreate(ctx, tx, out, nil)
	})
	if err != nil {
		return store.DeviceCreateOutcome{}, err
	}
	return out, nil
}

func (s *Devices) DeleteDeviceCreate(ctx context.Context, tenant, id string) error {
	result, err := s.db.ExecContext(ctx, `DELETE FROM device_create_outcomes WHERE tenant=$1 AND operation_id=$2`, tenant, id)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return store.ErrNotFound
	}
	return nil
}
